#!/usr/bin/env python3
"""归档 R2 专项的白名单摘要；不访问网络、凭据或数据库。"""

import argparse
import collections
import hashlib
import json
import re
from pathlib import Path


def read(path):
    return json.loads(path.read_text())


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def counts(response):
    return [response.get(key, 0) for key in
            ("uploaded", "downloaded", "deletedLocal", "deletedRemote")] + [
                len(response.get("conflicts", [])), len(response.get("failed", []))]


def normalize(value, prefix):
    """仅替换本轮随机前缀，保留样本名称、版本标识及响应计数。"""
    if isinstance(value, str):
        return value.replace(prefix, "<case>/")
    if isinstance(value, list):
        return [normalize(item, prefix) for item in value]
    if isinstance(value, dict):
        return {normalize(key, prefix): normalize(item, prefix) for key, item in value.items()}
    return value


def summarize_case(path, run):
    raw = read(path)
    if not raw["passed"]:
        raise ValueError(f"failed case: {path.name}")
    events = raw["events"]
    responses = [event for event in events if "response" in event]
    snapshots = {event["label"]: event for event in events if "label" in event}
    stable = next(event for event in events if event.get("label") == "stable")
    cleanup = next(event for event in events if event.get("phase") == "cleanup-independent-recheck")
    if not cleanup["readable"] or cleanup["objects"] or cleanup["multipart"]:
        raise ValueError(f"cleanup not empty/readable: {path.name}")
    if len(responses) < 4 or any(event["status"] != 200 or counts(event["response"]) != [0] * 6
                                 for event in responses[-4:]):
        raise ValueError(f"missing stable two preview/run rounds: {path.name}")
    if [event["phase"].rsplit("-", 1)[-1] for event in responses[-4:]] != ["GET", "POST", "GET", "POST"]:
        raise ValueError(f"stable rounds are not preview/run pairs: {path.name}")
    if stable["queue"] or stable["physicalCache"] or any(item["State"] == 1 for item in stable["receipts"]):
        raise ValueError(f"unfinished publication/cache: {path.name}")
    responses_out = []
    for event in responses:
        response = event["response"]
        if event["phase"].endswith("-POST"):
            state = snapshots[event["phase"]]
            failed = event["status"] != 200 or bool(response.get("failed"))
            if state["lastSyncAt"] is None or state["lastSyncFailed"] != failed:
                raise ValueError(f"run attempt metadata differs from response: {path.name}")
        row = {"phase": event["phase"], "status": event["status"]}
        if event["status"] == 200:
            row.update(counts=counts(response), first=response["isFirstSync"])
            if response.get("conflicts"):
                row["conflicts"] = response["conflicts"]
            if response.get("failed"):
                # runner 已替换私有凭据；归档再移除 URL，保留具体失败理由。
                row["failed"] = [{"key": item["key"], "reason": re.sub(r"https?://\S+", "<upstream-url>", item["reason"])}
                                 for item in response["failed"]]
        else:
            row["errorCode"] = response.get("error", {}).get("code", response.get("code"))
        responses_out.append(row)
    checkpoints = []
    for event in events:
        if "label" not in event or "-GET" in event["label"] or "-POST" in event["label"]:
            continue
        checkpoints.append({
            "label": event["label"], "baseline": event["baseline"],
            "receipts": [{key: receipt[key] for key in ("Key", "MD5", "ETag", "State")}
                         for receipt in event["receipts"]],
            "queueCount": len(event["queue"]), "physicalFiles": len(event["physicalCache"]),
            "physicalBytes": sum(event["physicalCache"].values()),
            "remaining": event["remaining"], "failureMessages": event["failureMessages"],
            "lastSyncFailed": event["lastSyncFailed"], "lastSyncAt": event["lastSyncAt"],
        })
    checks = [event for event in events if "verify" in event]
    for check in checks:
        if check["verify"] == "local-http" and (check["bytes"] != check["expectedBytes"] or
                                                check["sha256"] != check["expectedSHA256"]):
            raise ValueError(f"content mismatch: {path.name}")
    wire = raw["wire"]
    selected_wire = [event for event in wire if event.get("fault") or event["operation"] == "AbortMultipartUpload"]
    special = [event for event in events if event.get("phase") in
               ("sdk-abort-check", "between-sdk-attempts", "caller-outcome") or "boundary" in event]
    versions = [{key: event[key] for key in ("seq", "phase", "operation", "key", "etag", "listed") if key in event}
                for event in wire if event.get("etag") or event.get("listed")]
    result = {
        "case": raw["case"].removeprefix("TestPublicR2Faults/"), "run": run,
        "rawSHA256": digest(path), "passed": True,
        "responses": responses_out, "faultEvents": selected_wire,
        "operationAttempts": dict(collections.Counter(event["operation"] for event in wire)),
        "checkpoints": checkpoints, "contentChecks": checks, "special": special, "remoteVersions": versions,
        "stableZeroRounds": 2, "cleanup": {"objects": 0, "multipart": 0},
    }
    return normalize(result, raw["prefix"])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("runs", nargs="+", type=Path, help="已完成且通过的证据目录")
    parser.add_argument("--out", required=True, type=Path, help="摘要输出目录")
    args = parser.parse_args()
    cases, runs = [], []
    for directory in args.runs:
        cleanup = read(directory / "cleanup.json")
        if not cleanup["passed"] or not cleanup["readable"] or cleanup["objects"] or cleanup["multipart"]:
            raise ValueError(f"run not passed/empty: {directory.name}")
        manifest = read(directory / "manifest.json")
        source = directory / "source-files-sha256.json"
        runs.append({"name": directory.name, **manifest, "cleanup": cleanup,
                     "sourceFilesSHA256": read(source) if source.exists() else {},
                     "manifestSHA256": digest(directory / "manifest.json")})
        for path in sorted(directory.glob("TestPublicR2Faults_*.json")):
            cases.append(summarize_case(path, directory.name))
    coverage = collections.Counter(case["case"].split("-")[0] for case in cases)
    expected = {f"{group}{index}" for group, size in (("A", 10), ("B", 6), ("C", 8))
                for index in range(1, size + 1)}
    if set(coverage) != expected:
        raise ValueError(f"matrix coverage differs: got {sorted(coverage)}")
    metadata = {
        "schemaVersion": 1,
        "countsOrder": ["uploaded", "downloaded", "deletedLocal", "deletedRemote", "conflicts", "failed"],
        "runs": runs, "caseRuns": len(cases),
        "uniqueVariants": len({case["case"].rsplit("/", 1)[0] for case in cases}),
        "matrixCoverage": {key: coverage[key] for key in sorted(coverage, key=lambda key: (key[0], int(key[1:])))},
        "contentChecks": dict(collections.Counter(check["verify"] for case in cases for check in case["contentChecks"])),
        "faultSource": "test-client-or-fixture; no R2 service outage claimed",
        "boundary": "C8 characterizes unconditional retry; no concurrent-version protection claimed",
    }
    args.out.mkdir(parents=True, exist_ok=True)
    lines = "".join(json.dumps(case, ensure_ascii=False, separators=(",", ":")) + "\n" for case in cases)
    cases_path = args.out / "cases.ndjson"
    cases_path.write_text(lines)
    metadata["casesSHA256"] = digest(cases_path)
    (args.out / "summary.json").write_text(json.dumps(metadata, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({key: metadata[key] for key in ("caseRuns", "uniqueVariants", "matrixCoverage", "contentChecks", "casesSHA256")}, ensure_ascii=False))


if __name__ == "__main__":
    main()
