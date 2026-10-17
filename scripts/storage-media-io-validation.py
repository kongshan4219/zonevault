#!/usr/bin/env python3
"""Issue #36 的设备固件 UNC 验证；不等同于自然介质损坏、链路断开或写/Reset 故障。

仅接受仓库已授权的固定 4Kn HM-SMR 盘；先用独占空区验证单扇区标记和恢复。
不操作共享控制器，不调用 WRITE_LONG，不安装依赖，不读取生产配置或业务库。
"""
import argparse
import concurrent.futures
from contextlib import closing
import errno
import fcntl
import hashlib
import http.client
import importlib.util
import json
import mmap
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("real_fault", Path(__file__).with_name("storage-real-failure-validation.py"))
real = importlib.util.module_from_spec(spec)
spec.loader.exec_module(real)
REPO = Path(__file__).resolve().parent.parent
FIRST_SECTOR = 274726912
LOGICAL = 4096
SMOKE_ZONE = 7


def run(args, timeout=45):
    p = subprocess.run([str(a) for a in args], text=True, capture_output=True, timeout=timeout)
    return {"argv": [str(a) for a in args], "returncode": p.returncode, "stdout": p.stdout, "stderr": p.stderr}


def checked(args):
    result = run(args)
    assert result["returncode"] == 0, result
    return result["stdout"]


def zone_report(zone):
    assert 0 <= zone < real.LIMIT
    start = FIRST_SECTOR + zone * (real.ZONE // 512)
    report = checked(["sudo", "-n", "blkzone", "report", "-o", start, "-c", 1, real.BY_ID.resolve(strict=True)])
    m = re.search(r"start: 0x([0-9a-f]+), len 0x([0-9a-f]+), cap 0x([0-9a-f]+), wptr 0x([0-9a-f]+).*zcond:\s*([0-9]+)", report)
    assert m, report
    values = [int(v, 16) for v in m.groups()[:4]] + [int(m.group(5))]
    assert values[:3] == [start, real.ZONE // 512, real.ZONE // 512]
    path = real.MOUNT / "seq" / str(zone)
    assert path.stat().st_ino == 524 + zone
    assert path.stat().st_size == values[3] * 512
    return {"zone": zone, "start512": start, "logicalLBA": start * 512 // LOGICAL,
            "writtenBytes": values[3] * 512, "condition": values[4], "report": report}


def direct_block(path, body=None):
    flags = os.O_RDONLY if body is None else os.O_WRONLY | os.O_APPEND
    fd = os.open(path, flags | os.O_DIRECT)
    try:
        with mmap.mmap(-1, LOGICAL) as buf:
            if body is not None:
                assert len(body) == LOGICAL
                buf[:] = body
                n = os.write(fd, buf)
                os.fsync(fd)
                return {"bytes": n, "sha256": hashlib.sha256(body[:n]).hexdigest()}
            n = os.readv(fd, [buf])
            return {"bytes": n, "sha256": hashlib.sha256(buf[:n]).hexdigest()}
    finally:
        os.close(fd)


def health():
    result = run(["sudo", "-n", "smartctl", "-x", "-j", real.BY_ID.resolve(strict=True)])
    data = json.loads(result["stdout"])
    assert data["serial_number"] == "VFG45YYC" and data["model_name"] == "HSH721414ALN6M0"
    return {"returncode": result["returncode"], "data": data}


def mark_sector(zone, allowed=()):
    host = real.check_host(allowed)
    target = zone_report(zone)
    assert target["writtenBytes"] >= LOGICAL
    logical = Path("/sys/class/block", Path(host["device"]).name, "queue/logical_block_size").read_text().strip()
    assert logical == str(LOGICAL)
    identify = checked(["sudo", "-n", "hdparm", "-I", host["device"]])
    assert "WRITE_UNCORRECTABLE_EXT command" in identify
    # f 前缀强制 0x45/0xAA 固件标记；不允许退回会改写 ECC 的 WRITE_LONG。
    command = ["sudo", "-n", "hdparm", "--yes-i-know-what-i-am-doing", "--make-bad-sector",
               "f" + str(target["logicalLBA"]), host["device"]]
    result = run(command)
    assert result["returncode"] == 0 and "WRITE_UNC_EXT as flagged" in result["stdout"] and "succeeded" in result["stdout"], result
    return {"preflight": host, "target": target, "command": result, "after": zone_report(zone)}


def restore_mount(original):
    host = real.check_host()
    assert host["mount"][:3] == original["mount"][:3]
    if host["mount"][3] != original["mount"][3]:
        assert "ro" in host["mount"][3].split(",")
        checked(["sudo", "-n", "mount", "-o", "remount," + original["mount"][3], real.MOUNT])
    assert real.check_host()["mount"] == original["mount"]


def smoke(out):
    original = real.check_host()
    assert original["mount"][3] == "rw,noatime,errors=remount-ro"
    assert not real.zone_sizes(), "requires empty seq zones and exclusive authorized device"
    assert shutil.disk_usage(real.base.ROOT).free >= 8 * 1024**3
    root = Path(tempfile.mkdtemp(prefix="zvtest-real-fault-", dir=real.base.ROOT))
    (root / "fixture.owner").write_text("zonevault-sqlite-fixture-v1\n")
    lock = open(root / "fixture.lock", "w")
    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    path = real.MOUNT / "seq" / str(SMOKE_ZONE)
    result = {"case": "firmware-unc-read-smoke", "result": "fail", "fixture": str(root), "original": original,
              "faultSource": "device firmware WRITE_UNCORRECTABLE_EXT flagged sector", "physicalLinkFault": False}
    started = time.time()
    wrote = False
    try:
        result["healthBefore"] = health()
        assert result["healthBefore"]["data"]["smart_status"]["passed"]
        result["before"] = zone_report(SMOKE_ZONE)
        body = b"Z" * LOGICAL
        wrote = True
        result["write"] = direct_block(path, body)
        assert result["write"]["bytes"] == LOGICAL
        result["readBefore"] = direct_block(path)
        assert result["readBefore"] == result["write"]
        result["fault"] = mark_sector(SMOKE_ZONE)
        try:
            value = direct_block(path)
        except OSError as e:
            result["actualReadError"] = {"errno": e.errno, "error": str(e), "bytes": 0, "operation": "O_DIRECT readv", "path": str(path)}
            # 当前内核把 BLK_STS_MEDIUM 映射为 ENODATA；保留原码，不伪造 EIO。
            assert e.errno in (errno.EIO, errno.ENODATA), e
        else:
            raise AssertionError(("expected device error, got data", value))
        result["afterError"] = zone_report(SMOKE_ZONE)
        result["healthAfterError"] = health()
        # 本例没有元数据引用，仅本例单块；恢复挂载后 Reset 这一区，再写新数据验证标记已解除。
        restore_mount(original)
        os.truncate(path, 0)
        assert zone_report(SMOKE_ZONE)["writtenBytes"] == 0
        result["rewrite"] = direct_block(path, body)
        result["readAfterRewrite"] = direct_block(path)
        assert result["rewrite"] == result["readAfterRewrite"] == result["write"]
        result["result"] = "pass"
    finally:
        try:
            restore_mount(original)
            if wrote:
                assert set(real.zone_sizes()) <= {SMOKE_ZONE}
                os.truncate(path, 0)
            assert not real.zone_sizes()
            result["postflight"] = real.check_host()
            result["afterCleanup"] = zone_report(SMOKE_ZONE)
            result["healthAfterCleanup"] = health()
            shutil.rmtree(root)
            result["cleanup"] = {"fixtureRemoved": True, "allSeqZonesEmpty": True, "originalMountRestored": True}
        except BaseException as e:
            result["cleanupError"] = repr(e)
            result["result"] = "fail"
            raise
        finally:
            lock.close()
            result["kernelLog"] = run(["sudo", "-n", "journalctl", "-k", "--since", "@" + str(int(started)), "--no-pager", "-o", "short-monotonic"])
            if result["result"] == "pass":
                log = result["kernelLog"]["stdout"]
                if result["kernelLog"]["returncode"] or not all(s in log for s in ["error: { UNC }", "Sense Key : Medium Error", "lba marked bad by application client", "sector 278396928"]):
                    result["result"] = "fail"
                    result["evidenceError"] = "native ATA/SCSI error chain missing"
            real.base.write_json(out / "result.json", result)
    return result


def purge_file(f, ident, name):
    f.clients[0].api("DELETE", "/files/" + ident, want=204)
    trash = f.clients[0].api("GET", "/files/trash?pageSize=200")["items"]
    target = next(n["id"] for n in trash if n["name"] == name)
    f.clients[0].api("POST", "/files/trash/purge", {"ids": [target]}, 204)
    del f.baseline[name]


def media_state(f, phase):
    # 故意标记的独立文件单列为不可读，其他所有既有内容仍要求逐字节校验。
    with closing(f.db()) as db:
        db.execute("BEGIN")
        assert db.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
        rows = [dict(r) for r in db.execute("SELECT id,name,size_bytes,content_id FROM files WHERE type='file'")]
        rows += [dict(r) for r in db.execute("SELECT id,display_name AS name,size_bytes,content_id FROM trashed_files WHERE entry_type='file'")]
        segments = [dict(r) for r in db.execute("SELECT * FROM zone_content_segments ORDER BY content_id,segment_order")]
        queue = [dict(r) for r in db.execute("SELECT * FROM upload_tasks")]
    verified, bad = [], []
    for row in rows:
        ss = [s for s in segments if s["content_id"] == row["content_id"]]
        if row["name"] == "media-target.bin":
            assert len(ss) == 1 and ss[0]["zone"] == 3 and ss[0]["offset"] == 0 and ss[0]["length"] == LOGICAL
            bad.append({"name": row["name"], "zone": 3, "offset": 0, "bytes": LOGICAL, "status": "intentionally firmware-marked; not recovered"})
            continue
        body = b""
        for s in ss:
            with open(real.MOUNT / "seq" / str(s["zone"]), "rb") as stream:
                stream.seek(s["offset"])
                body += stream.read(s["length"])
        expected = f.baseline[row["name"]]
        assert len(body) == row["size_bytes"] == expected["bytes"] and real.base.digest(body) == expected["sha256"]
        verified.append({"name": row["name"], "bytes": len(body), "sha256": real.base.digest(body)})
    assert {r["name"] for r in verified} == set(f.baseline) - {"media-target.bin"}
    assert len(bad) == 1 and not queue
    cache = {p.name:p.stat().st_size for p in f.cache_root.iterdir() if p.is_file() and p.name != "zonevaultd.lock"}
    assert not cache
    result = {"phase": phase, "integrity": "ok", "verified": verified, "markedFile": bad, "queue": [], "cache": cache,
              "allNonemptyZones": real.zone_sizes(), "markedZone": zone_report(3)}
    f.observations.append(result)
    return result


def marked_download(f, ident):
    req = urllib.request.Request(f.clients[0].base + "/api/v1/files/" + ident + "/content")
    result = {}
    try:
        with f.clients[0].opener.open(req, timeout=20) as response:
            result.update(status=response.status, declaredBytes=response.headers.get("Content-Length"))
            try:
                body = response.read()
            except http.client.IncompleteRead as e:
                result.update(bytes=len(e.partial), error=type(e).__name__, missingBytes=e.expected)
            else:
                raise AssertionError(("marked file download unexpectedly completed", response.status, len(body)))
    except urllib.error.HTTPError as e:
        assert e.code >= 500
        result.update(status=e.code, bytes=len(e.read()), error="HTTPError")
    return result


def application(binary, out):
    f = real.RealFixture(binary, out)
    record = {"case": "firmware-unc-gc-source-and-download", "result": "fail", "preflight": f.original,
              "faultSource": "device firmware WRITE_UNCORRECTABLE_EXT flagged sector", "physicalLinkFault": False,
              "binarySHA256": real.base.digest(binary.read_bytes())}
    started = time.time()
    try:
        record["healthBefore"] = health()
        f.prepare()
        # 补齐第 2 区的本例死数据，使专门受损文件独占第 3 区，所有控制内容位于其它区。
        tail = real.ZONE - (real.MOUNT / "seq/2").stat().st_size
        filler2 = f.upload("media-fill2.bin", b"P" * tail)
        ident = f.upload("media-target.bin", b"B" * LOGICAL)
        filler3 = f.upload("media-fill3.bin", b"J" * (real.ZONE - LOGICAL))
        purge_file(f, filler2, "media-fill2.bin")
        purge_file(f, filler3, "media-fill3.bin")
        before = f.snapshot("before-media-mark")
        with closing(f.db()) as db:
            loc = db.execute("SELECT s.zone,s.offset,s.length FROM files f JOIN zone_content_segments s ON s.content_id=f.content_id WHERE f.name='media-target.bin'").fetchall()
        assert [tuple(r) for r in loc] == [(3, 0, LOGICAL)]
        assert zone_report(3)["writtenBytes"] == real.ZONE
        f.arm("zone.open")
        with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
            future = pool.submit(f.clients[0].gc)
            record["barrier"] = f.hit()
            assert record["barrier"]["detail"] == {"zone": 4, "length": LOGICAL}
            try:
                record["fault"] = mark_sector(3, [f.proc.pid])
                # 只驱逐本例源区的干净缓存，确保已打开的 GC 源句柄也实际向设备发起读取。
                fd = os.open(real.MOUNT / "seq/3", os.O_RDONLY)
                try:
                    os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
                finally:
                    os.close(fd)
            finally:
                os.write(f.gate, b"c")
            response = future.result(timeout=30)
        f.disarm()
        record["gc"] = response
        assert response["status"] == 200 and any(e.get("failed") for e in response["events"])
        assert not any(e.get("reclaimed", 0) or e.get("bytesReclaimed", 0) for e in response["events"])
        events = [json.loads(line) for line in (f.root / "fault-events.jsonl").read_text().splitlines()]
        assert not any(e["point"] in ["zone.reset", "gc.switched"] for e in events)
        errors = [e for e in events if e["point"] == "zone.source-read.failed"]
        assert len(errors) == 1 and errors[0]["detail"]["errno"] in (errno.EIO, errno.ENODATA)
        assert errors[0]["detail"]["bytes"] == 0 and errors[0]["detail"]["sourcePath"] == str(real.MOUNT / "seq/3")
        record["nativeSourceError"] = errors[0]
        marked = media_state(f, "after-gc-read-failure")
        assert marked["allNonemptyZones"] == {n:v for n,v in before["zoneBytes"].items() if v}
        record["downloadFailure"] = marked_download(f, ident)
        f.stop()
        bundle = out / "before-cleanup-bundle"
        bundle.mkdir(mode=0o700)
        record["sqliteBundle"] = {}
        for suffix in ["", "-wal", "-shm"]:
            src = Path(str(f.database_path) + suffix)
            if src.exists():
                data = src.read_bytes()
                target = bundle / src.name
                target.write_bytes(data)
                target.chmod(0o600)
                record["sqliteBundle"][src.name] = {"bytes":len(data), "sha256":real.base.digest(data)}
        record["healthBeforeCleanup"] = health()
        restore_mount(f.original)
        f.start()
        record["downloadFailureAfterStartup"] = marked_download(f, ident)
        media_state(f, "after-startup-marked-file-still-unreadable")
        # 只能显式删除本例受损文件再经正常 GC 清区，不能把 Reset 当作受损数据恢复。
        purge_file(f, ident, "media-target.bin")
        record["recoveryGC"] = f.clients[0].gc()
        assert record["recoveryGC"]["status"] == 200 and not any(e.get("failed") for e in record["recoveryGC"]["events"])
        recovery_events = [json.loads(line) for line in (f.root / "fault-events.jsonl").read_text().splitlines()]
        resets = [e for e in recovery_events if e["point"] == "zone.reset.done" and e["detail"]["zone"] == 3]
        assert len(resets) == 1
        # 同一轮 GC 可把其它存活段迁回刚清空的区；以实际 Reset 与完整读回判定，不要求仍为空。
        record["markedZoneReset"] = resets[0]
        record["markedZoneAfterRecoveryGC"] = zone_report(3)
        f.snapshot("after-explicit-marked-file-deletion-and-gc")
        f.verify_http()
        record["cleanup"] = f.cleanup()
        assert not real.zone_sizes()
        record["postflight"] = real.check_host()
        assert record["postflight"]["mount"] == f.original["mount"]
        record["healthAfterCleanup"] = health()
        record["result"] = "pass"
    except BaseException as e:
        record["error"] = repr(e)
        record["retainedFixture"] = str(f.root)
        f.disarm()
        if f.proc is not None:
            try:
                os.write(f.gate, b"c")
            except (BrokenPipeError, OSError):
                pass
        f.stop()
        restore_mount(f.original)
        raise
    finally:
        record.update(observations=f.observations, processes=f.processes, baseline=f.baseline)
        record["kernelLog"] = run(["sudo", "-n", "journalctl", "-k", "--since", "@" + str(int(started)), "--no-pager", "-o", "short-monotonic"])
        if record["result"] == "pass":
            log = record["kernelLog"]["stdout"]
            if record["kernelLog"]["returncode"] or not all(s in log for s in ["error: { UNC }", "Sense Key : Medium Error", "lba marked bad by application client", "sector 276299776"]):
                record["result"] = "fail"
                record["evidenceError"] = "native ATA/SCSI error chain missing"
        real.base.write_json(out / "result.json", record)
    return record


def cleanup_retained(binary, out, source):
    old = json.loads(source.read_text())
    assert old["case"] == "firmware-unc-gc-source-and-download"
    root = Path(old["retainedFixture"])
    assert root.parent == real.base.ROOT and root.name.startswith("zvtest-real-fault-") and root.resolve() == root
    assert (root / "fixture.owner").read_text() == "zonevault-sqlite-fixture-v1\n"
    host = real.check_host()
    assert host["mount"] == old["preflight"]["mount"]
    with open(root / "fixture.lock", "a+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        target = json.loads((root / "target.json").read_text())
        previous = Path("/proc", str(target["parentPID"]), "stat")
        assert not previous.exists() or previous.read_text().rsplit(")", 1)[1].split()[19] != target["parentStart"]
        target.update(parentPID=os.getpid(), parentStart=Path("/proc/self/stat").read_text().rsplit(")", 1)[1].split()[19])
        real.base.write_json(root / "target.json", target)
        f = real.RealFixture.__new__(real.RealFixture)
        f.root, f.lock, f.binary, f.out, f.proc = root, lock, str(binary), out, None
        f.password = (root / "cleanup-password").read_text()
        f.observations, f.processes, f.readonly, f.original = [], [], False, host
        f.baseline = old["baseline"]
        cfg = json.loads((root / "test-config.json").read_text())
        f.clients = [real.base.Client("http://" + cfg["listen_addr"]) for _ in range(2)]
        try:
            f.disarm()
            f.start()
            targets = [r for r in f.clients[0].files() if r["name"] == "media-target.bin"]
            if targets:
                assert len(targets) == 1
                media_state(f, "retained-control-content-before-cleanup")
                purge_file(f, targets[0]["id"], "media-target.bin")
            f.snapshot("retained-before-cleanup")
            f.verify_http()
            result = {"case": "cleanup", "result": "pass", "sourceResultSHA256": real.base.digest(source.read_bytes()), "cleanup": f.cleanup(),
                      "observations": f.observations, "processes": f.processes, "postflight": real.check_host()}
            assert not real.zone_sizes()
            real.base.write_json(out / "result.json", result)
            return result
        finally:
            f.stop()


def main():
    if not __debug__:
        raise RuntimeError("safety assertions require Python without -O/PYTHONOPTIMIZE")
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--run-smoke", action="store_true")
    mode.add_argument("--run-app", action="store_true")
    mode.add_argument("--cleanup-result", type=Path)
    parser.add_argument("--binary", type=Path, default=REPO / "build/zonevaultd-media-fault")
    parser.add_argument("--out", type=Path, default=REPO / "build/validation/media-io-smoke")
    args = parser.parse_args()
    if not (args.run_smoke or args.run_app or args.cleanup_result):
        print(json.dumps({"scope": "one device-firmware marked read error; not physical link/write/Reset failure",
                          "device": str(real.BY_ID), "zone": SMOKE_ZONE, "bytes": LOGICAL,
                          "recovery": "only own unreferenced zone Reset, rewrite/read, Reset; restore original mount"}, indent=2))
        return
    assert os.getuid() != 0
    out = args.out.resolve()
    assert out.is_relative_to(REPO / "build/validation")
    out.mkdir(parents=True, exist_ok=False)
    sources = ["scripts/storage-media-io-validation.py", "scripts/storage-real-failure-validation.py",
               "scripts/storage-failure-validation.py", "internal/storage/zonefs.go", "internal/faultprobe/enabled.go",
               "internal/realfault/guard.go", "cmd/zonevaultd/fault_real.go"]
    manifest = {"commit": checked(["git", "-C", REPO, "rev-parse", "HEAD"]).strip(), "kernel": list(os.uname()),
                "sourceSHA256": {p:real.base.digest((REPO / p).read_bytes()) for p in sources}, "result": "fail",
                "scope": "device-firmware flagged UNC only; physical link, write and Reset faults remain untested"}
    if args.run_app or args.cleanup_result:
        manifest["binarySHA256"] = real.base.digest(args.binary.read_bytes())
    try:
        with open("/srv/cache/zonevault-performance.lock", "a+") as perf, open("/srv/cache/zonevault-authorized-device.lock", "a+") as device:
            fcntl.flock(perf, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fcntl.flock(device, fcntl.LOCK_EX | fcntl.LOCK_NB)
            if args.cleanup_result:
                result = cleanup_retained(args.binary.resolve(), out, args.cleanup_result.resolve())
            else:
                result = smoke(out) if args.run_smoke else application(args.binary.resolve(), out)
            assert result["result"] == "pass"
            manifest["result"] = "pass"
            print("PASS", result["case"], flush=True)
    finally:
        real.base.write_json(out / "manifest.json", manifest)


if __name__ == "__main__":
    main()
