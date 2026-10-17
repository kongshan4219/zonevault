#!/usr/bin/env python3
"""Issue #38：独立普通文件 zone 的接收、清理及提交回执窗口验证。

复用既有全服务 fixture 与字节/账本判定器；HTTP、SigV4 和 SQL 取证使用 Python 标准库。
不接受真实设备、已有数据库或生产配置。只终止本控制器创建的服务进程。
"""
import argparse
import concurrent.futures
from contextlib import closing
import datetime
import fcntl
import hashlib
import hmac
import http.client
import importlib.util
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import urllib.parse
import urllib.error
import uuid
import xml.etree.ElementTree as ET

if not __debug__:
    raise SystemExit("此验证器必须保留安全及完整性断言，禁止 python -O")

spec = importlib.util.spec_from_file_location("storage_failure", Path(__file__).with_name("storage-failure-validation.py"))
base = importlib.util.module_from_spec(spec)
sys.dont_write_bytecode = True
spec.loader.exec_module(base)
digest, write_json = base.digest, base.write_json
NEW = b"N" * 65537


class Client(base.Client):
    def files(self):
        # S3 桶绑定目录；下载判定仍覆盖其下每一个文件。
        result, parents = [], [None]
        while parents:
            parent = parents.pop()
            path = "/files?pageSize=200" + ("&parentId=" + parent if parent else "")
            for row in self.api("GET", path)["items"]:
                if row["type"] == "folder":
                    parents.append(row["id"])
                else:
                    result.append(row)
        return result

    def invalid_upload(self):
        boundary = "zvfault-invalid-hash"
        payload = (f'--{boundary}\r\nContent-Disposition: form-data; name="sha256"\r\n\r\n' + "0" * 64 +
                   f'\r\n--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="invalid.bin"\r\n\r\n').encode()
        payload += b"invalid-content" * 500 + f"\r\n--{boundary}--\r\n".encode()
        return self.request("POST", "/files/upload", payload, "multipart/form-data; boundary=" + boundary)


class Fixture(base.Fixture):
    def __init__(self, binary, out):
        super().__init__(binary, out)
        cfg_path = self.root / "test-config.json"
        cfg = json.loads(cfg_path.read_text())
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            self.s3addr = "127.0.0.1:" + str(sock.getsockname()[1])
        cfg["s3"] = {"listen_addr": self.s3addr, "max_object_bytes": base.CACHE}
        write_json(cfg_path, cfg)
        self.clients = [Client(c.base) for c in self.clients]
        self.buckets = []
        self.copy_number = 0

    def arm(self, point, action="kill", hit=1, size=0, match=""):
        write_json(self.root / "fault.tmp", {"id": str(uuid.uuid4()), "point": point,
                   "action": action, "hit": hit, "bytes": size, "match": match})
        (self.root / "fault.tmp").replace(self.root / "fault.json")

    def snapshot(self, phase, copied=False):
        old = self.root / "crash-snapshot"
        if copied and old.exists():
            self.copy_number += 1
            old.rename(self.root / f"crash-snapshot-{self.copy_number}")
        result = super().snapshot(phase, copied)
        with closing(self.db(old / "metadata.db" if copied else None)) as db:
            db.execute("BEGIN")
            result["multipart"] = {
                "sessions": db.execute("SELECT count(*) FROM s3_multipart_uploads").fetchone()[0],
                "parts": db.execute("SELECT count(*) FROM s3_multipart_parts").fetchone()[0],
                "files": {str(p.relative_to(self.cache_root)): {"bytes": p.stat().st_size, "sha256": digest(p.read_bytes())}
                          for p in (self.cache_root / "multipart").rglob("*") if p.is_file()},
            }
            result["publications"] = [{"task": bytes(r[0]).hex(), "key": r[1], "state": r[2]}
                                      for r in db.execute("SELECT task_id,object_key,state FROM s3_sync_publications")]
        return result

    def setup_s3(self):
        self.credential = self.clients[0].api("POST", "/s3/credentials", {}, 201)
        self.add_bucket("source")

    def add_bucket(self, name):
        folder = self.clients[0].api("POST", "/files/folders", {"name": name}, 201)
        bucket = self.clients[0].api("POST", "/s3/buckets", {"name": name, "rootFileId": folder["id"]}, 201)
        self.buckets.append(bucket["id"])
        return bucket

    def s3_connection(self, method, path, body=b"", declared=None):
        # 独立实现固定测试路径的标准 SigV4，不调用被测 Go 签名代码；凭据只存在内存中。
        now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
        stamp, payload = now[:8], digest(body)
        scope = stamp + "/us-east-1/s3/aws4_request"
        parsed = urllib.parse.urlsplit(path)
        query = "&".join(k + "=" + v for k, v in sorted(
            (urllib.parse.quote(k, safe="-_.~"), urllib.parse.quote(v, safe="-_.~"))
            for k, v in urllib.parse.parse_qsl(parsed.query, keep_blank_values=True)))
        signed = "host;x-amz-content-sha256;x-amz-date"
        canonical = (method + "\n" + parsed.path + "\n" + query + "\n" +
                     f"host:{self.s3addr}\nx-amz-content-sha256:{payload}\nx-amz-date:{now}\n\n" + signed + "\n" + payload)
        key = ("AWS4" + self.credential["secretAccessKey"]).encode()
        for part in [stamp, "us-east-1", "s3", "aws4_request"]:
            key = hmac.new(key, part.encode(), hashlib.sha256).digest()
        signature = hmac.new(key, ("AWS4-HMAC-SHA256\n" + now + "\n" + scope + "\n" + digest(canonical.encode())).encode(), hashlib.sha256).hexdigest()
        headers = {"X-Amz-Date": now, "X-Amz-Content-Sha256": payload,
                   "Content-Length": str(len(body) if declared is None else declared),
                   "Authorization": f'AWS4-HMAC-SHA256 Credential={self.credential["accessKeyId"]}/{scope}, SignedHeaders={signed}, Signature={signature}'}
        conn = http.client.HTTPConnection(self.s3addr, timeout=20)
        conn.putrequest(method, path)
        for name, value in headers.items():
            conn.putheader(name, value)
        conn.endheaders()
        return conn

    def s3(self, method, path, body=b"", want=200):
        conn = self.s3_connection(method, path, body)
        try:
            conn.send(body)
            response = conn.getresponse()
            result = {"status": response.status, "body": response.read().decode(), "etag": response.getheader("ETag")}
            if want is not None:
                assert response.status == want, result
            return result
        finally:
            conn.close()

    def multipart(self):
        self.setup_s3()
        result = self.s3("POST", "/source/new.bin?uploads=")
        self.upload_id = next(x.text for x in ET.fromstring(result["body"]).iter() if x.tag.endswith("UploadId"))
        self.part_etags = []
        for number, size in [(1, 4097), (2, 5003)]:
            result = self.s3("PUT", self.part_path(number), b"P" * size)
            self.part_etags.append(result["etag"])
        self.snapshot("multipart-seeded")

    def part_path(self, number):
        return f"/source/new.bin?partNumber={number}&uploadId={self.upload_id}"

    def abort(self):
        return self.s3("DELETE", "/source/new.bin?uploadId=" + self.upload_id, want=None)

    def complete(self):
        body = f"<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>{self.part_etags[0]}</ETag></Part></CompleteMultipartUpload>".encode()
        return self.s3("POST", "/source/new.bin?uploadId=" + self.upload_id, body, want=None)

    def sync_seed(self):
        self.setup_s3()
        self.baseline["new.bin"] = {"bytes": len(NEW), "sha256": digest(NEW), "owner": 0}
        self.s3("PUT", "/source/new.bin", NEW)
        self.drain()
        dest = self.add_bucket("destination")
        target = self.clients[0].api("POST", "/s3-sync/targets", {
            "bucketId": dest["id"], "endpoint": "http://" + self.s3addr, "remoteBucket": "source", "region": "us-east-1",
            "accessKeyId": self.credential["accessKeyId"], "secretAccessKey": self.credential["secretAccessKey"]}, 201)
        self.sync_path = "/s3-sync/targets/" + target["id"] + "/run"
        self.snapshot("sync-seeded")

    def assert_not_listening(self):
        for addr in [urllib.parse.urlsplit(self.clients[0].base).netloc, self.s3addr]:
            host, port = addr.split(":")
            with socket.socket() as sock:
                assert sock.connect_ex((host, int(port))) != 0, "failed startup unexpectedly listening"

    def cleanup(self):
        for ident in self.buckets:
            self.clients[0].api("DELETE", "/s3/buckets/" + ident, want=204)
        return super().cleanup()


def cases():
    result = []
    def add(name, mode, point, match="", action="kill", hit=1, size=0):
        result.append(dict(id=name, mode=mode, point=point, match=match, action=action, hit=hit, size=size))
    def remove(name, mode, point, hits=(1,)):
        for hit in hits:
            for suffix in ["", ".done"]:
                add(f"{name}-{hit}-{'after' if suffix else 'before'}", mode, point + suffix, hit=hit)
    def sql(name, mode, statement, error=False):
        add(name + "-before", mode, "sqlite.exec.before", statement)
        add(name + "-after", mode, "sqlite.exec.return", statement)
        if error:
            add(name + "-error", mode, "sqlite.exec.before", statement, "eio")
    add("receive-http", "http-partial", "cache.write", size=1024)
    add("receive-s3", "s3-partial", "cache.write", size=1024)
    remove("cache-file", "upload", "cache.file-remove")
    remove("cache-discard", "discard", "cache.discard-remove")
    remove("cache-retry", "retry", "cache.retry-remove")
    sql("queue-delete", "upload", "DELETE FROM `upload_tasks`")
    remove("shared-cache-file", "shared", "cache.file-remove")
    sql("shared-queue-delete", "shared", "DELETE FROM `upload_tasks`")
    remove("startup-orphan", "startup-orphan", "cache.orphan-remove")
    add("startup-orphan-error", "startup-orphan", "cache.orphan-remove", action="eio")
    sql("startup-queue", "startup-queue", "DELETE FROM `upload_tasks`", True)
    for mode in ["gc", "startup-pending"]:
        for table in ["zone_content_segments", "zone_contents"]:
            sql(mode + "-" + table, mode, "DELETE FROM `" + table + "`", mode.startswith("startup"))
    for mode in ["abort", "complete"]:
        remove(mode + "-part", mode, "multipart.part-remove", (1, 2))
        remove(mode + "-directory", mode, "multipart.dir-remove")
        for table in ["s3_multipart_parts", "s3_multipart_uploads"]:
            sql(mode + "-" + table, mode, "DELETE FROM `" + table + "`")
    for table in ["s3_multipart_parts", "s3_multipart_uploads"]:
        sql("startup-" + table, "startup-multipart", "DELETE FROM `" + table + "`", True)
    remove("startup-multipart-directory", "startup-multipart", "multipart.startup-remove")
    add("startup-multipart-directory-error", "startup-multipart", "multipart.startup-remove", action="eio")
    for name, mode, point, statement in [
        ("receipt-queue", "upload", "sqlite.commit.return", "INSERT INTO `upload_tasks`"),
        ("receipt-content", "upload", "sqlite.exec.return", "UPDATE `zone_contents` SET status"),
        ("receipt-file", "upload", "sqlite.exec.return", "INSERT INTO `files`"),
        ("receipt-overwrite", "overwrite", "sqlite.exec.return", "UPDATE `files` SET size_bytes"),
        ("receipt-gc", "gc", "sqlite.exec.return", "UPDATE `zone_content_segments` SET zone"),
        ("receipt-sync-queue", "sync", "sqlite.commit.return", "INSERT INTO `s3_sync_publications`"),
        ("receipt-sync-file", "sync", "sqlite.commit.return", "UPDATE `s3_sync_publications` SET state"),
    ]:
        add(name, mode, point, statement)
    return result


def interrupted(future):
    try:
        value = future.result(timeout=25)
        if isinstance(value, tuple):
            return {"status": value[0], "body": value[1].decode(errors="replace")}
        return value
    except (OSError, urllib.error.URLError, http.client.HTTPException) as exc:
        return {"interrupted": type(exc).__name__}


def partial_request(f, s3):
    if s3:
        conn = f.s3_connection("PUT", f.part_path(3), b"Q" * 32768)
        conn.send(b"Q" * 8192)
    else:
        boundary = "zvfault-stream"
        prefix = (f'--{boundary}\r\nContent-Disposition: form-data; name="sha256"\r\n\r\n' + digest(b"Q" * 32768) +
                  f'\r\n--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="new.bin"\r\n\r\n').encode()
        parsed = urllib.parse.urlsplit(f.clients[0].base)
        conn = http.client.HTTPConnection(parsed.netloc, timeout=20)
        cookies = next(h.cookiejar for h in f.clients[0].opener.handlers if hasattr(h, "cookiejar"))
        conn.putrequest("POST", "/api/v1/files/upload")
        conn.putheader("Cookie", "; ".join(c.name + "=" + c.value for c in cookies))
        conn.putheader("Content-Type", "multipart/form-data; boundary=" + boundary)
        conn.putheader("Content-Length", str(len(prefix) + 32768 + len(boundary) + 8))
        conn.endheaders()
        conn.send(prefix + b"Q" * 8192)
    try:
        response = conn.getresponse()
        return {"status": response.status, "body": response.read().decode()}
    finally:
        conn.close()


def seed_pending(f, orphan_queue=False):
    f.arm("cache.removed" if orphan_queue else "zone.appended", hit=1 if orphan_queue else 2)
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        request = pool.submit(f.clients[0].upload, "new.bin", NEW)
        f.observations.append({"phase": "seed-hit", "event": f.hit()})
        f.stop(signal.SIGKILL)
        f.snapshot("seed-crash", copied=True)
        f.observations.append({"phase": "seed-request", "response": interrupted(request)})


def verify_receipt(record):
    # 屏障标志之外，必须用另一 SQLite 连接读到实际行/位置变化；参数不进入探针日志。
    hit, before = record["hit"], record["before"]
    assert hit["detail"]["committed"] is True and hit["detail"]["callerReturned"] is False
    case = record["case"]["id"]
    proof = {"separateConnection": True, "queueRows": len(before["queue"]),
             "publishedCopies": sum(v["name"] == "new.bin" for v in before["verified"])}
    if case in ["receipt-queue", "receipt-sync-queue"]:
        assert len(before["queue"]) == 1 and sum(before["cache"].values()) == len(NEW)
    if case == "receipt-content":
        assert any(c["sha256"] == digest(NEW) and c["status"] == "committed" for c in before["contents"])
        assert proof["publishedCopies"] == 0
    if case in ["receipt-file", "receipt-overwrite", "receipt-sync-file"]:
        assert proof["publishedCopies"] == (2 if case == "receipt-sync-file" else 1)
        assert len(before["queue"]) == 1
    if case.startswith("receipt-sync"):
        expected_state = int(case == "receipt-sync-file")
        assert len(before["publications"]) == 1 and before["publications"][0]["state"] == expected_state
        assert before["publications"][0]["task"] == before["queue"][0]["id"]
        proof["publicationState"] = expected_state
    if case == "receipt-gc":
        old = {s["id"]: s for s in record["initial"]["segments"]}
        changed = [s for s in before["segments"] if s["id"] in old and
                   (s["zone"], s["offset"]) != (old[s["id"]]["zone"], old[s["id"]]["offset"])]
        assert len(changed) == 1
        proof["positionChanges"] = [{"before": old[s["id"]], "after": s} for s in changed]
    record["commitProof"] = proof


def run_case(binary, out, case, identity):
    out.mkdir(parents=True)
    f = Fixture(binary, out)
    record = {"case": case, "result": "fail", "environment": "ordinary-file synthetic zones",
              "build": identity,
              "faultSource": "process SIGKILL" if case["action"] == "kill" else "software EIO",
              "controller": {"pid": os.getpid(), "startTicks": Path(f"/proc/{os.getpid()}/stat").read_text().split()[21]}}
    try:
        f.prepare()
        record["initial"] = f.observations[0]
        mode = case["mode"]
        f.baseline["new.bin"] = {"bytes": len(NEW), "sha256": digest(NEW), "owner": 0}
        if mode in ["abort", "complete", "s3-partial", "startup-multipart"]:
            f.multipart()
            if mode == "complete":
                f.baseline["new.bin"] = {"bytes": 4097, "sha256": digest(b"P" * 4097), "owner": 0}
        elif mode == "sync":
            f.sync_seed()
        elif mode == "overwrite":
            f.setup_s3()
            f.s3("PUT", "/source/new.bin", b"old")
            f.drain()
        if mode in ["startup-pending", "startup-queue"]:
            seed_pending(f, mode == "startup-queue")
        elif mode.startswith("startup"):
            f.stop()
            if mode == "startup-orphan":
                (f.cache_root / "stage-orphan").write_bytes(b"uncommitted orphan")
        if mode == "shared":
            f.arm("content.pending")
            with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                request = pool.submit(f.clients[0].upload, "new.bin", NEW)
                record["sharedSeedHit"] = f.hit()
                for owner, name in [(0, "sibling.bin"), (1, "other.bin")]:
                    status, _ = f.clients[owner].upload(name, NEW)
                    assert status == 202
                    f.baseline[name] = {"bytes": len(NEW), "sha256": digest(NEW), "owner": owner}
                seed = f.snapshot("shared-queue-seeded")
                assert len(seed["queue"]) == 3 and sorted(seed["cache"].values()) == [len(NEW), len(NEW)]
                record["request"] = interrupted(request)
                f.arm(case["point"], match=case["match"])
                os.write(f.gate, b"c")
                record["hit"] = f.hit()
                record["before"] = f.snapshot("at-barrier")
                f.stop(signal.SIGKILL)
        elif mode == "retry":
            f.arm("cache.discard-remove", "pause-eio")
            with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                request = pool.submit(f.clients[0].invalid_upload)
                record["cleanupFailure"] = f.hit()
                f.arm(case["point"])
                os.write(f.gate, b"c")
                record["failedRequest"] = interrupted(request)
                record["hit"] = f.hit()
                record["before"] = f.snapshot("at-barrier")
                f.stop(signal.SIGKILL)
        else:
            f.arm(case["point"], case["action"], case["hit"], case["size"], case["match"])
            if mode.startswith("startup"):
                f.start(wait=False)
                record["hit"] = f.hit()
                if case["action"] == "eio":
                    assert f.proc.wait(timeout=20) == 1
                    f.assert_not_listening()
                    record["startupRefused"] = True
                    f.stop()
                else:
                    f.assert_not_listening()
                    record["before"] = f.snapshot("at-startup-barrier")
                    f.stop(signal.SIGKILL)
            else:
                operation = {
                    "gc": f.clients[0].gc, "upload": lambda: f.clients[0].upload("new.bin", NEW),
                    "discard": f.clients[0].invalid_upload, "abort": f.abort, "complete": f.complete,
                    "s3-partial": lambda: partial_request(f, True), "http-partial": lambda: partial_request(f, False),
                    "overwrite": lambda: f.s3("PUT", "/source/new.bin", NEW),
                    "sync": lambda: f.clients[0].request("POST", f.sync_path),
                }[mode]
                with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
                    request = pool.submit(operation)
                    record["hit"] = f.hit()
                    record["before"] = f.snapshot("at-barrier")
                    if case["id"].startswith("receipt-"):
                        verify_receipt(record)
                    if mode.endswith("partial"):
                        assert record["hit"]["detail"]["written"] == 1024
                        assert any(name.startswith("stage-") and size == 1024 for name, size in record["before"]["cache"].items())
                        assert not record["before"]["queue"]
                        if mode == "s3-partial":
                            assert record["before"]["multipart"]["parts"] == 2
                            assert sorted(p["bytes"] for p in record["before"]["multipart"]["files"].values()) == [4097, 5003]
                        record["partialRequest"] = {"declaredFileBytes": 32768, "sentFileBytes": 8192, "writtenBytes": 1024}
                    f.stop(signal.SIGKILL)
                    record["request"] = interrupted(request)
        record["crashed"] = f.snapshot("after-kill-before-reconcile", copied=True)
        f.restart()
        recovered = f.snapshot("recovered")
        record["recovered"] = recovered
        assert recovered["multipart"] == {"sessions": 0, "parts": 0, "files": {}}
        assert not recovered["queue"] and not recovered["cache"]
        names = [n["name"] for n in f.clients[0].files()]
        expected = mode in ["upload", "shared", "overwrite", "sync", "complete", "startup-pending", "startup-queue"]
        assert ("new.bin" in names) == expected, (case, names)
        if mode == "shared":
            assert "sibling.bin" in names and "other.bin" in {n["name"] for n in f.clients[1].files()}
        expected_messages = int(case["id"] in ["receipt-file", "cache-file-1-before", "shared-cache-file-1-before", "shared-queue-delete-before"])
        assert len(recovered["failureMessages"]) == expected_messages, (case, recovered["failureMessages"])
        if expected_messages:
            message = recovered["failureMessages"][0]
            assert message["kind"] == "write_failure"
            assert message["path"] == ("/sibling.bin" if case["id"] == "shared-cache-file-1-before" else "/new.bin")
        if mode == "sync":
            assert names.count("new.bin") == 2
            assert all(p["state"] == 1 for p in recovered["publications"])
            # 重复执行同步不得产生重复发布或内容改变。
            response = f.clients[0].api("POST", f.sync_path)
            assert not response.get("failed") and response.get("downloaded", 0) == 0, response
            record["syncReplay"] = response
        f.verify_http()
        gc = f.clients[0].gc()
        assert gc["status"] == 200 and not any(e.get("failed") for e in gc["events"]), gc
        f.snapshot("after-manual-gc")
        f.verify_http()
        record["cleanup"] = f.cleanup()
        record["result"] = "pass"
    except BaseException as exc:
        record["error"] = repr(exc)
        record["retainedFixture"] = str(f.root)
        f.stop()
        raise
    finally:
        record.update(observations=f.observations, processes=f.processes)
        write_json(out / "result.json", record)
    return record


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("build/zonevaultd-fault"))
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--case", help="只执行精确用例 ID 或此前缀")
    args = parser.parse_args()
    binary, out = args.binary.resolve(), args.out.resolve()
    assert binary.is_file()
    out.mkdir(parents=True, exist_ok=False)
    source_paths = subprocess.check_output(["git", "ls-files", "--cached", "--others", "--exclude-standard", "*.go", "go.mod", "go.sum", "scripts/storage*.py"], text=True).splitlines()
    sources = {p: digest(Path(p).read_bytes()) for p in source_paths}
    identity = {"binarySHA256": digest(binary.read_bytes()),
                "sourceCommit": subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip(),
                "sourceManifestSHA256": digest(json.dumps(sources, sort_keys=True).encode())}
    with open("/srv/cache/zonevault-performance.lock", "a+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        results = []
        selected = [c for c in cases() if not args.case or c["id"] == args.case or c["id"].startswith(args.case + "-")]
        assert selected, "no matching cases"
        for case in selected:
            print("RUN", case["id"], flush=True)
            result = run_case(binary, out / case["id"], case, identity)
            results.append({"id": case["id"], "result": result["result"], "cleanup": result["cleanup"]})
            print("PASS", case["id"], flush=True)
        assert sources == {p: digest(Path(p).read_bytes()) for p in source_paths}, "sources changed during validation"
        assert digest(binary.read_bytes()) == identity["binarySHA256"], "binary changed during validation"
        write_json(out / "summary.json", {**identity, "sourceFiles": sources,
            "faultSource": "SIGKILL or software EIO; no physical I/O fault or power loss", "cases": results})


if __name__ == "__main__":
    main()
