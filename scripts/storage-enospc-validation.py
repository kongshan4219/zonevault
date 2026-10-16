#!/usr/bin/env python3
"""Issue #35：新建 64 MiB ext4 镜像内的实际 ENOSPC，不接受设备或生产配置参数。

--plan 只打印资源/恢复安排；--run 需事先批准新增 loop 与私有 namespace 挂载操作。
只使用 Python 标准库及已有 unshare/setpriv/mount/mkfs.ext4 工具，不安装依赖。
"""
import argparse
from contextlib import closing
import errno
import fcntl
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import select
import shutil
import signal
import subprocess
import sys
import time

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("synthetic_fault", Path(__file__).with_name("storage-failure-validation.py"))
base = importlib.util.module_from_spec(spec)
spec.loader.exec_module(base)
REPO = Path(__file__).resolve().parent.parent
CAP = 64 * 1024**2
HEADROOM = 8 * 1024**3
WORKSPACE_BUDGET = 512 * 1024**2
CASES = ["cache-stream", "wal-write", "wal-commit", "checkpoint-main", "queue-commit", "content-commit"]


def command(args):
    p = subprocess.run([str(a) for a in args], text=True, capture_output=True, timeout=45)
    assert p.returncode == 0, (args, p.returncode, p.stderr)
    return p.stdout


def space(path):
    s = os.statvfs(path)
    return {"total": s.f_blocks*s.f_frsize, "available": s.f_bavail*s.f_frsize,
            "free": s.f_bfree*s.f_frsize, "inodesFree": s.f_favail}


def host_check():
    s = space(base.ROOT)
    assert s["available"] >= HEADROOM + CAP, s
    return s


def sha256_file(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def plan():
    return {"cases": CASES, "imageBytes": CAP, "maxConcurrentImages": 1,
            "hostFreeMinimum": HEADROOM, "workspaceBudgetBytes": WORKSPACE_BUDGET,
            "fixturePattern": str(base.ROOT / "zvtest-fault-<random>"),
            "image": "<fixture>/bounded.ext4", "mount": "<fixture>/cachefs OR <fixture>/sqlite",
            "fill": "<mount>/enospc-fill", "locks": ["/srv/cache/zonevault-performance.lock", "<fixture>/fixture.lock"],
            "commands": ["sudo -n unshare --mount --propagation private --fork setpriv --reuid <caller> --regid <caller> --init-groups python3 <this-script> --namespace ...",
                         "mkfs.ext4 -q -F -m 0 -E nodiscard,lazy_itable_init=0,lazy_journal_init=0 <new-image>",
                         "sudo -n mount -t ext4 -o loop,nosuid,nodev,noexec,nodelalloc <new-image> <new-mount>",
                         "sudo -n chown <caller-uid>:<caller-gid> <verified-new-mount>"],
            "recovery": ["stop only recorded child processes", "copy DB/WAL/SHM together before releasing filler",
                         "remove only this fixture's enospc-fill", "restart own instance; integrity/reference/HTTP/queue/budget checks",
                         "delete own data via HTTP and explicitly GC synthetic zones", "stop own instance",
                         "sudo -n umount <verified-new-mount>", "verify autoclear loop detached; if needed detach only matching owned loop",
                         "delete own image and fixture; keep evidence outside bounded filesystem"],
            "scope": "bounded ext4 exhaustion; ordinary-file synthetic zones; no physical disk exhaustion or power-loss claim"}


class Image:
    def __init__(self, f, kind):
        self.f = f
        self.path = f.root / "bounded.ext4"
        self.mount = f.root / kind
        self.filler = self.mount / "enospc-fill"
        self.mounted = False
        self.loop = None
        self.evidence = {"before": host_check(), "image": str(self.path), "mount": str(self.mount), "capacity": CAP}

    def attach(self):
        self.mount.mkdir()
        with open(self.path, "xb") as image:
            os.posix_fallocate(image.fileno(), 0, CAP)
            os.fsync(image.fileno())
        assert self.path.stat().st_size == CAP and self.path.resolve() == self.path
        command(["mkfs.ext4", "-q", "-F", "-m", "0", "-E", "nodiscard,lazy_itable_init=0,lazy_journal_init=0", self.path])
        command(["sudo", "-n", "mount", "-t", "ext4", "-o", "loop,nosuid,nodev,noexec,nodelalloc", self.path, self.mount])
        self.mounted = True
        info = json.loads(command(["findmnt", "--json", "--mountpoint", self.mount]))["filesystems"][0]
        self.loop = info["source"]
        assert info["fstype"] == "ext4" and self.loop.startswith("/dev/loop")
        mapping = command(["sudo", "-n", "losetup", "-j", self.path])
        assert mapping.startswith(self.loop+":") and str(self.path) in mapping
        assert self.mount.stat().st_dev != self.f.root.stat().st_dev
        assert space(self.mount)["total"] <= CAP
        command(["sudo", "-n", "chown", f"{os.getuid()}:{os.getgid()}", self.mount])
        self.evidence.update(mountInfo=info, loop=self.loop, initialSpace=space(self.mount), namespace=os.readlink("/proc/self/ns/mnt"))

    def fill(self, keep=0):
        host_check()
        # 从 1 MiB 降到单块预分配，直到内核实际返回 ENOSPC；不使用稀疏长度冒充占用。
        with open(self.filler, "xb", buffering=0) as f:
            length = 0
            failures = []
            for step in [1024**2, 4096]:
                while length + step <= CAP:
                    try:
                        os.posix_fallocate(f.fileno(), length, step)
                        length += step
                    except OSError as e:
                        assert e.errno == errno.ENOSPC, e
                        failures.append({"operation": "posix_fallocate", "errno": e.errno, "allocated": length, "requested": step})
                        break
            os.fsync(f.fileno())
            full = space(self.mount)
            assert failures and full["available"] == 0, full
            if keep:
                f.truncate(length-keep)
                os.fsync(f.fileno())
        result = {"full": full, "nativeErrors": failures, "keptFree": keep, "after": space(self.mount), "host": host_check()}
        self.evidence["pressure"] = result
        return result

    def release(self):
        self.filler.unlink(missing_ok=True)
        self.evidence["released"] = space(self.mount)
        assert self.evidence["released"]["available"] > 1024**2

    def detach(self, remove=True):
        assert self.f.proc is None, "own service must stop before unmount"
        if self.mounted:
            info = json.loads(command(["findmnt", "--json", "--mountpoint", self.mount]))["filesystems"][0]
            assert info["source"] == self.loop
            mapping = command(["sudo", "-n", "losetup", "-j", self.path])
            assert mapping.startswith(self.loop+":") and str(self.path) in mapping
            command(["sudo", "-n", "umount", self.mount])
            self.mounted = False
        mapping = command(["sudo", "-n", "losetup", "-j", self.path])
        if mapping:
            assert self.loop and mapping.startswith(self.loop+":") and str(self.path) in mapping
            command(["sudo", "-n", "losetup", "-d", self.loop])
        assert not command(["sudo", "-n", "losetup", "-j", self.path])
        if remove:
            self.path.unlink(missing_ok=True)
        self.evidence.update(unmounted=True, loopDetached=True, imageRemoved=not self.path.exists(), hostAfter=host_check())


class Fixture(base.Fixture):
    def __init__(self, binary, out, case):
        self.case = case
        super().__init__(binary, out)
        self.image = Image(self, "cachefs" if case == "cache-stream" else "sqlite")

    @property
    def database_path(self):
        return self.root / ("metadata.db" if self.case == "cache-stream" else "sqlite/metadata.db")

    @property
    def cache_root(self):
        return self.root / ("cachefs/upload-cache" if self.case == "cache-stream" else "upload-cache")

    def mount(self):
        self.image.attach()
        self.cache_root.mkdir(exist_ok=True)
        p = self.root / "test-config.json"
        cfg = json.loads(p.read_text())
        cfg["sqlite"]["path"] = str(self.database_path)
        cfg["upload_cache"]["dir"] = str(self.cache_root)
        base.write_json(p, cfg)

    def bundle(self):
        assert self.proc is None
        host_check()
        sources = [p for suffix in ["", "-wal", "-shm"] if (p := Path(str(self.database_path)+suffix)).exists()]
        bundle_bytes = sum(p.stat().st_size for p in sources)
        evidence_bytes = sum(p.stat().st_size for p in self.out.parent.rglob("*") if p.is_file())
        # 为镜像、两份分析/取证副本与其余小文件预留空间；超预算时保留镜像并中止。
        assert bundle_bytes <= CAP and evidence_bytes + CAP + 3*bundle_bytes + 16*1024**2 <= WORKSPACE_BUDGET
        dest = self.out / "before-recovery-bundle"
        dest.mkdir(mode=0o700)
        hashes = {}
        for suffix in ["", "-wal", "-shm"]:
            src = Path(str(self.database_path)+suffix)
            if src.exists():
                target = dest / src.name
                shutil.copyfile(src, target)
                target.chmod(0o600)
                hashes[src.name] = {"bytes": target.stat().st_size, "sha256": sha256_file(target)}
        assert "metadata.db" in hashes
        # 分析另用副本，原始成套取证不交给 SQLite 打开或自动改写 SHM。
        self.snapshot("before-recovery-copied", copied=True)
        return hashes

    def finish(self):
        cleanup = super().cleanup(remove=False)
        self.image.detach()
        shutil.rmtree(self.root)
        self.lock.close()
        cleanup["fixtureRemoved"] = not self.root.exists()
        cleanup.update(imageRemoved=True, loopDetached=True, unmounted=True)
        return cleanup


def events(f):
    return [json.loads(line) for line in (f.root / "fault-events.jsonl").read_text().splitlines()]


def hold_tasks(f, sharing=True, point="content.pending"):
    body = b"Q"*8193
    f.arm(point)
    status, response = f.clients[0].upload("new.bin", body)
    assert status == 202, (status, response)
    hit = f.hit()
    assert hit["point"] == point
    names = [(0, "new.bin"), (0, "sibling.bin"), (1, "other.bin")] if sharing else [(0, "new.bin")]
    for owner, name in names:
        if name != "new.bin":
            status, response = f.clients[owner].upload(name, body)
            assert status == 202, (status, response)
        f.baseline[name] = {"bytes": len(body), "sha256": base.digest(body), "owner": owner}
    snap = f.snapshot("held-before-pressure")
    assert len(snap["queue"]) == len(names)
    assert sum(snap["cache"].values()) == len(body)*(2 if sharing else 1)
    return hit, snap


def application_case(f, record):
    content = f.case == "content-commit"
    record["barrier"], before = hold_tasks(f, sharing=not content, point="segment.inserted" if content else "content.pending")
    record["pressure"] = f.image.fill(65536 if f.case == "cache-stream" else 0)
    if content:
        os.write(f.gate, b"c")
        deadline = time.monotonic()+15
        while time.monotonic() < deadline:
            log = (f.out / "server.log").read_text()
            errors = [s for s in log.splitlines() if "commit content:" in s and "database or disk is full" in s]
            if errors:
                record["nativeError"] = errors[0]
                break
            time.sleep(.02)
        else:
            raise AssertionError("native SQLite content commit failure not observed")
    else:
        requests = []
        bodies = [b"R"*(256*1024)] if f.case == "cache-stream" else [b"R"*8193, b"Q"*8193]
        for n, body in enumerate(bodies):
            status, response = f.clients[0].upload(f"rejected-{n}.bin", body)
            requests.append({"status": status, "response": response.decode(), "inputBytes": len(body)})
            assert status == 500, requests
        record["requests"] = requests
        if f.case == "cache-stream":
            failure = [e for e in events(f) if e["point"] == "cache.stage.failed"][-1]
            assert failure["detail"]["errno"] == errno.ENOSPC and 0 < failure["detail"]["bytes"] < len(bodies[0]), failure
            record["actualWriteError"] = failure
        else:
            failures = [e for e in events(f) if e["point"] == "queue.insert.failed"]
            assert len(failures) == 2 and all(e["detail"].get("sqliteCode") == 13 for e in failures), failures
            record["nativeErrors"] = failures
    after = f.snapshot("under-pressure")
    assert after["queue"] == before["queue"] and after["cache"] == before["cache"], (before, after)
    assert sorted(after["verified"], key=lambda r:r["name"]) == sorted(before["verified"], key=lambda r:r["name"]), "publication despite failed transaction"
    assert not any(e["point"] == "zone.reset" for e in events(f)), "unexpected Reset during pressure"
    if not content:
        closed = [e for e in events(f) if e["point"] == "cache.closed"][-1]
        assert closed["detail"]["remaining"] == f.cache_budget-sum(before["cache"].values()), closed
        record["budgetAfterFailure"] = closed
    f.verify_http()
    f.stop(signal.SIGKILL)
    record["sqliteBundle"] = f.bundle()
    f.image.release()
    f.restart()
    f.snapshot("after-recovery")
    f.verify_http()
    assert all("rejected-" not in n["name"] for c in f.clients for n in c.files())


def read_line(proc):
    assert select.select([proc.stdout], [], [], 20)[0], "SQLite helper timeout"
    line = proc.stdout.readline()
    assert line, f"SQLite helper exited: {proc.poll()}"
    return json.loads(line)


def check_probe_transaction(f, path=None):
    with closing(f.db(path)) as db:
        assert db.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
        control = db.execute("SELECT value FROM zvtest_enospc_control WHERE id=1").fetchone()[0]
        rows = db.execute("SELECT id,payload FROM zvtest_enospc_tx").fetchall()
        assert control == "committed-control", control
        assert len(rows) == (1 if f.case == "checkpoint-main" else 0), rows
        checks = [{"id":r[0], "bytes":len(r[1]), "sha256":base.digest(r[1])} for r in rows]
        if checks:
            assert checks == [{"id":1, "bytes":2097152, "sha256":base.digest(bytes(2097152))}], checks
        return {"control":control, "rows":checks, "integrity":"ok"}


def sqlite_case(f, helper, record):
    f.stop()
    with open(f.out / "sqlite-helper.log", "w") as log:
        p = subprocess.Popen([str(helper), str(f.root), f.case], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, text=True)
        identity = {"pid": p.pid, "startTicks": Path(f"/proc/{p.pid}/stat").read_text().split()[21]}
        try:
            record["sqliteReady"] = read_line(p)
            assert record["sqliteReady"]["phase"] == "ready"
            record["pressure"] = f.image.fill()
            p.stdin.write("continue\n"); p.stdin.flush()
            record["sqliteFailure"] = read_line(p)
            assert record["sqliteFailure"]["phase"] == "failed"
            assert record["sqliteFailure"]["sqliteCode"] & 255 in [13, 10]
        finally:
            if p.poll() is None:
                p.kill()
            identity["returncode"] = p.wait(timeout=20)
            record["sqliteHelper"] = identity
            p.stdin.close(); p.stdout.close()
    assert identity["returncode"] == -signal.SIGKILL
    record["sqliteBundle"] = f.bundle()
    record["transactionBeforeRecovery"] = check_probe_transaction(f, f.root / "crash-snapshot/metadata.db")
    f.image.release()
    f.restart()
    f.snapshot("after-recovery")
    f.verify_http()
    record["transactionAfterRecovery"] = check_probe_transaction(f)
    assert record["transactionAfterRecovery"] == record["transactionBeforeRecovery"]


def run_case(binary, helper, out, case):
    out.mkdir(mode=0o700)
    f = Fixture(binary, out, case)
    record = {"case": case, "result": "fail", "faultSource": "actual bounded ext4 ENOSPC", "physicalDiskExhaustion": False,
              "zoneEnvironment": "ordinary-file synthetic", "recoveryStop": "SIGKILL only own child, after recording actual error"}
    try:
        f.mount()
        f.prepare()
        if case in ["cache-stream", "queue-commit", "content-commit"]:
            application_case(f, record)
        else:
            sqlite_case(f, helper, record)
        assert not any(e.get("action") in ["eio", "enospc", "short"] or "injectedErrno" in e["detail"] for e in events(f))
        record["recoveryManualGC"] = f.clients[0].gc()
        assert record["recoveryManualGC"]["status"] == 200 and not any(e.get("failed") for e in record["recoveryManualGC"]["events"])
        f.snapshot("after-recovery-manual-gc")
        f.verify_http()
        record["cleanup"] = f.finish()
        record["result"] = "pass"
    except BaseException as e:
        record["error"] = repr(e)
        f.stop(signal.SIGKILL if f.proc is not None and f.proc.poll() is None else signal.SIGTERM)
        if f.database_path.exists() and not (out / "before-recovery-bundle").exists():
            try:
                record["sqliteBundle"] = f.bundle()
            except Exception as capture:
                record["captureError"] = repr(capture)
        f.image.detach(remove=False)
        record["retainedFixture"] = str(f.root)
        f.lock.close()
        raise
    finally:
        record.update(image=f.image.evidence, observations=f.observations, processes=f.processes)
        base.write_json(out / "result.json", record)
    return record


def main():
    if not __debug__:
        raise RuntimeError("safety checks require assertions: unset PYTHONOPTIMIZE and do not use -O")
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--plan", action="store_true")
    parser.add_argument("--run", action="store_true")
    parser.add_argument("--namespace", action="store_true", help=argparse.SUPPRESS)
    parser.add_argument("--host-mount-ns", help=argparse.SUPPRESS)
    parser.add_argument("--case", choices=CASES)
    parser.add_argument("--binary", type=Path, default=REPO / "build/zonevaultd-enospc")
    parser.add_argument("--helper", type=Path, default=REPO / "build/storage-enospc-sqlite")
    parser.add_argument("--output", type=Path, default=REPO / "build/validation/filesystem-enospc")
    args = parser.parse_args()
    if args.plan or not (args.run or args.namespace):
        print(json.dumps(plan(), ensure_ascii=False, indent=2)); return
    assert os.getuid() != 0, "controller and service must run as invoking user"
    output = args.output.resolve()
    assert output.is_relative_to(REPO / "build/validation")
    if not args.namespace:
        assert not output.exists(), "use a fresh evidence directory"
        output.mkdir(parents=True, mode=0o700)
        cmd = ["sudo", "-n", "unshare", "--mount", "--propagation", "private", "--fork", "setpriv",
               "--reuid", str(os.getuid()), "--regid", str(os.getgid()), "--init-groups",
               "python3", str(Path(__file__).resolve()), "--namespace", "--host-mount-ns", os.readlink("/proc/self/ns/mnt"),
               "--binary", str(args.binary.resolve()), "--helper", str(args.helper.resolve()), "--output", str(output)]
        if args.case: cmd += ["--case", args.case]
        raise SystemExit(subprocess.call(cmd))
    assert args.host_mount_ns and args.host_mount_ns != os.readlink("/proc/self/ns/mnt")
    assert not any("shared:" in line.split(" - ")[0] for line in Path("/proc/self/mountinfo").read_text().splitlines())
    assert "CapEff:\t0000000000000000" in Path("/proc/self/status").read_text()
    def interrupted(signum, frame):
        raise InterruptedError(f"controller received signal {signum}")
    signal.signal(signal.SIGTERM, interrupted)
    base.ROOT.mkdir(exist_ok=True)
    with open("/srv/cache/zonevault-performance.lock", "a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        selected = [args.case] if args.case else CASES
        summary = {"plan": plan(), "hostNamespace": args.host_mount_ns, "namespace": os.readlink("/proc/self/ns/mnt"),
                   "commit": command(["git", "-C", REPO, "rev-parse", "HEAD"]).strip(),
                   "binarySHA256": sha256_file(args.binary), "helperSHA256": sha256_file(args.helper),
                   "kernel": list(os.uname()), "sourceSHA256": {}, "cases": [{"case":c, "result":"not-run"} for c in selected]}
        for name in ["scripts/storage-enospc-validation.py", "scripts/storage-enospc-sqlite.go", "scripts/storage-failure-validation.py",
                     "cmd/zonevaultd/fault_enabled.go", "cmd/zonevaultd/fault_enabled_test.go", "internal/faultprobe/enabled.go",
                     "internal/uploadcache/uploadcache.go", "internal/zonewrite/zonewrite.go"]:
            summary["sourceSHA256"][name] = sha256_file(REPO/name)
        try:
            for status in summary["cases"]:
                case = status["case"]
                print("RUN", case, flush=True)
                status["result"] = "fail"
                result = run_case(args.binary.resolve(), args.helper.resolve(), output / case, case)
                status["result"] = result["result"]
                print("PASS", case, flush=True)
        finally:
            summary["counts"] = {state:sum(s["result"] == state for s in summary["cases"]) for state in ["pass", "fail", "blocked", "not-run"]}
            base.write_json(output / "summary.json", summary)


if __name__ == "__main__":
    main()
