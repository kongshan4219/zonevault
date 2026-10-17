#!/usr/bin/env python3
"""Issue #33：仅普通文件模拟 zone；使用标准库独立下载、SQL/物理账本核对及父子管道。

先构建 build/zonevaultd-fault（-tags zvfault）。不接受真实设备或既有配置参数。
失败时停止自己的子进程并保留带锁标记的 fixture；成功后经接口清数据、手动 GC 再删除。
"""
import argparse
import concurrent.futures
from contextlib import closing
import fcntl
import hashlib
import http.cookiejar
import http.client
import json
import os
from pathlib import Path
import secrets
import select
import shutil
import signal
import socket
import sqlite3
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path("/srv/cache/zonevault-sqlite-tests")
ZONE_SIZE, ZONES, CACHE = 65536, 16, 4 * 1024 * 1024


def digest(b):
    return hashlib.sha256(b).hexdigest()


def write_json(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + "\n")


class Client:
    def __init__(self, base):
        self.base = base
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def request(self, method, path, body=None, content_type="application/json"):
        if body is not None and not isinstance(body, bytes):
            body = json.dumps(body).encode()
        req = urllib.request.Request(self.base + "/api/v1" + path, body, method=method,
                                     headers={"Content-Type": content_type})
        try:
            with self.opener.open(req, timeout=20) as response:
                return response.status, response.read()
        except urllib.error.HTTPError as e:
            return e.code, e.read()

    def api(self, method, path, body=None, want=200):
        status, data = self.request(method, path, body)
        assert status == want, (method, path, status, data[:400])
        return json.loads(data) if data else None

    def upload(self, name, body):
        boundary = "zvfault-fixed-boundary"
        payload = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"sha256\"\r\n\r\n{digest(body)}\r\n"
                   f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"{name}\"\r\n"
                   "Content-Type: application/octet-stream\r\n\r\n").encode() + body + f"\r\n--{boundary}--\r\n".encode()
        return self.request("POST", "/files/upload", payload, "multipart/form-data; boundary=" + boundary)

    def files(self):
        return self.api("GET", "/files?pageSize=200")["items"]

    def gc(self):
        status, body = self.request("POST", "/admin/gc/deep/run", {"threshold":99, "count":16})
        events = [json.loads(line) for line in body.splitlines()]
        return {"status":status, "events":events}


class Fixture:
    device_id = "zvfault-independent-device"
    zone_size, zone_numbers, cache_budget = ZONE_SIZE, range(ZONES), CACHE

    @property
    def zone_root(self):
        return self.root / "zones"

    @property
    def database_path(self):
        return self.root / "metadata.db"

    @property
    def cache_root(self):
        return self.root / "upload-cache"

    def __init__(self, binary, out):
        ROOT.mkdir(parents=True, exist_ok=True)
        assert shutil.disk_usage(ROOT).free >= 8 * 1024**3, "preserve 8 GiB cache headroom"
        self.root = Path(tempfile.mkdtemp(prefix="zvtest-fault-", dir=ROOT))
        self.lock = open(self.root / "fixture.lock", "w")
        fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        (self.root / "fixture.owner").write_text("zonevault-sqlite-fixture-v1\n")
        self.binary, self.out, self.proc = str(binary), out, None
        self.password = secrets.token_hex(24)
        self.observations, self.processes, self.baseline = [], [], {}
        self.root.joinpath("upload-cache").mkdir()
        base = self.root / "sys/zvfault"
        attrs = {"device/wwid":"zvfault-independent-device", "device/serial":"zvfault",
                 "device/model":"synthetic", "device/vendor":"test", "queue/zoned":"host-managed",
                 "queue/chunk_sectors":str(ZONE_SIZE//512), "queue/nr_zones":str(ZONES),
                 "queue/max_open_zones":"128", "queue/logical_block_size":"4096", "size":str(ZONE_SIZE//512*ZONES)}
        for name, value in attrs.items():
            p = base / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(value + "\n")
        (self.root / "zones/seq").mkdir(parents=True)
        for n in range(ZONES):
            (self.root / f"zones/seq/{n}").touch()
        (self.root / "mounts").write_text(f"/dev/zvfault {self.root}/zones zonefs rw 0 0\n")
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            addr = "127.0.0.1:" + str(s.getsockname()[1])
        write_json(self.root / "test-config.json", {"listen_addr":addr,
                   "sqlite":{"path":str(self.root / "metadata.db")},
                   "upload_cache":{"dir":str(self.root / "upload-cache"), "max_bytes":CACHE}})
        self.clients = [Client("http://" + addr) for _ in range(2)]

    def start(self, initial=False, barrier=False, wait=True):
        assert self.proc is None
        r, w = os.pipe()
        gr, gw = os.pipe()
        self.notify, self.gate = r, gw
        env = {k:v for k,v in os.environ.items() if not k.startswith(("ZV_FAULT_", "ZV_PERF_"))}
        env.update(ZV_FAULT_ROOT=str(self.root), ZV_FAULT_NOTIFY_FD=str(w), ZV_FAULT_GATE_FD=str(gr))
        self.log = open(self.out / "server.log", "ab")
        self.proc = subprocess.Popen([self.binary, "-config", str(self.root / "test-config.json")],
            env=env, pass_fds=(w, gr), stdout=self.log, stderr=self.log)
        os.close(w)
        os.close(gr)
        self.processes.append({"pid":self.proc.pid, "startTicks":Path(f"/proc/{self.proc.pid}/stat").read_text().split()[21]})
        if not wait:
            return
        if barrier:
            event = self.hit()
            assert event["point"] == "startup.ready"
            self.observations.append({"phase":"startup-budget", "event":event})
            snapshot = self.snapshot("after-reconcile-before-workers")
            assert event["detail"]["max"]-event["detail"]["remaining"] == sum(snapshot["cache"].values())
            os.write(self.gate, b"c")
        end = time.monotonic() + 20
        while time.monotonic() < end:
            if self.proc.poll() is not None:
                raise RuntimeError("child exited before listening; see server.log")
            try:
                self.clients[0].request("GET", "/auth/session")
                break
            except (OSError, urllib.error.URLError):
                time.sleep(.03)
        else:
            raise RuntimeError("child startup timeout")
        self.clients[0].api("POST", "/auth/login", {"username":"admin", "password":"admininit" if initial else self.password})
        if initial:
            self.clients[0].api("POST", "/auth/change-password", {"currentPassword":"admininit", "newPassword":self.password})
            self.clients[0].api("POST", "/admin/users", {"username":"sentinel", "password":self.password}, 201)
        self.clients[1].api("POST", "/auth/login", {"username":"sentinel", "password":self.password})

    def stop(self, sig=signal.SIGTERM):
        if self.proc is None:
            return
        sent = self.proc.poll() is None
        if sent:
            self.proc.send_signal(sig)
        result = self.proc.wait(timeout=20)
        self.processes[-1].update(requestedSignal=int(sig) if sent else None, exitSignal=-result if result < 0 else None, returncode=result)
        if sig == signal.SIGKILL:
            assert result == -signal.SIGKILL
        self.proc = None
        os.close(self.notify)
        os.close(self.gate)
        self.log.close()

    def arm(self, point, action="kill", hit=1, size=0):
        write_json(self.root / "fault.tmp", {"id":str(uuid.uuid4()), "point":point, "action":action, "hit":hit, "bytes":size})
        (self.root / "fault.tmp").replace(self.root / "fault.json")

    def disarm(self):
        (self.root / "fault.json").unlink(missing_ok=True)

    def hit(self):
        assert select.select([self.notify], [], [], 20)[0], "fault point not reached"
        b = b""
        while not b.endswith(b"\n"):
            chunk = os.read(self.notify, 1)
            assert chunk, "child pipe closed before fault point"
            b += chunk
        event = json.loads(b)
        assert event["pid"] == self.proc.pid
        return event

    def db(self, path=None):
        db = sqlite3.connect("file:" + str(path or self.database_path) + "?mode=ro", uri=True)
        db.row_factory = sqlite3.Row
        return db

    def drain(self):
        end = time.monotonic() + 20
        while time.monotonic() < end:
            with closing(self.db()) as db:
                q = db.execute("SELECT count(*) FROM upload_tasks").fetchone()[0]
                p = db.execute("SELECT count(*) FROM zone_contents WHERE status='pending'").fetchone()[0]
            if q == p == 0:
                return
            time.sleep(.04)
        raise RuntimeError(f"queue did not drain: tasks={q} pending={p}")

    def upload(self, name, body, owner=0):
        status, result = self.clients[owner].upload(name, body)
        assert status == 202, (status, result)
        self.drain()
        self.baseline[name] = {"bytes":len(body), "sha256":digest(body), "owner":owner}
        return next(n["id"] for n in self.clients[owner].files() if n["name"] == name)

    def prepare(self):
        self.start(initial=True)
        self.clients[0].api("POST", "/admin/devices", {"devicePath":"/dev/zvfault", "deviceId":"zvfault-independent-device"}, 201)
        self.upload("active.bin", b"A"*4097)
        trash = self.upload("trash.bin", b"T"*5003)
        filler = self.upload("filler.bin", b"F"*49152)
        self.upload("empty.bin", b"")
        self.upload("cross-zone.bin", b"X"*65537)
        self.upload("shared.bin", b"A"*4097, 1)
        for ident in [trash, filler]:
            self.clients[0].api("DELETE", "/files/"+ident, want=204)
        trash_rows = self.clients[0].api("GET", "/files/trash?pageSize=200")["items"]
        filler_trash = next(n["id"] for n in trash_rows if n["name"] == "filler.bin")
        self.clients[0].api("POST", "/files/trash/purge", {"ids":[filler_trash]}, 204)
        del self.baseline["filler.bin"]
        self.snapshot("before")
        self.verify_http()

    def snapshot(self, phase, copied=False):
        source = None
        bundle = {}
        if copied:
            assert self.proc is None
            snap = self.root / "crash-snapshot"
            snap.mkdir()
            for name in ["metadata.db", "metadata.db-wal", "metadata.db-shm"]:
                p = self.database_path.parent / name
                if p.exists():
                    b = p.read_bytes()
                    (snap / name).write_bytes(b)
                    bundle[name] = {"bytes":len(b), "sha256":digest(b)}
            source = snap / "metadata.db"
        with closing(self.db(source)) as db:
            db.execute("BEGIN")
            assert db.execute("PRAGMA integrity_check").fetchone()[0] == "ok"
            contents = {bytes(r["id"]).hex():dict(r) for r in db.execute("SELECT * FROM zone_contents")}
            segments = [dict(r) for r in db.execute("SELECT * FROM zone_content_segments ORDER BY content_id,segment_order")]
            rows = [dict(r) for r in db.execute("SELECT id,name,size_bytes,content_id FROM files WHERE type='file'")]
            rows += [dict(r) for r in db.execute("SELECT id,display_name AS name,size_bytes,content_id FROM trashed_files WHERE entry_type='file'")]
            tasks = [dict(r) for r in db.execute("SELECT id,user_id,sha256,path,size_bytes FROM upload_tasks")]
            messages = [dict(r) for r in db.execute("SELECT kind,path,detail FROM failure_messages ORDER BY created_at,id")]
            devices = {bytes(r[0]).hex():r[1] for r in db.execute("SELECT id,device_id FROM devices")}
        checks = []
        known = set()
        for row in rows:
            cid = bytes(row["content_id"]).hex()
            content = contents[cid]
            assert content["status"] == "committed" and devices[bytes(content["device_id"]).hex()] == self.device_id
            data = b""
            for s in segments:
                if bytes(s["content_id"]).hex() == cid:
                    with open(self.zone_root / f'seq/{s["zone"]}', "rb") as f:
                        f.seek(s["offset"])
                        part = f.read(s["length"])
                    assert len(part) == s["length"], (phase, row["name"], "short content", s["zone"],s["offset"],len(part),s["length"])
                    data += part
            expected = self.baseline.get(row["name"])
            assert expected, ("unexpected published file", row["name"])
            assert len(data) == row["size_bytes"] == expected["bytes"] and digest(data) == expected["sha256"], (phase, row["name"], "corruption")
            known.add(row["name"])
            checks.append({"name":row["name"], "bytes":len(data), "sha256":digest(data)})
        assert set(self.baseline) - {"new.bin","sibling.bin","other.bin"} <= known, (phase, "missing baseline", known)
        physical = {n:(self.zone_root / f"seq/{n}").stat().st_size for n in self.zone_numbers}
        referenced = {bytes(row["content_id"]).hex() for row in rows}
        assert all(bytes(s["content_id"]).hex() in contents for s in segments), (phase, "segment without content")
        incomplete_unreferenced = []
        covered = {n:[] for n in physical}
        for cid, content in contents.items():
            ss = [s for s in segments if bytes(s["content_id"]).hex() == cid]
            if content["status"] == "committed" and sum(s["length"] for s in ss) != content["size_bytes"]:
                # 死账本按 segments→content 两次幂等 DELETE；中间窗口可有无引用的残行。
                assert cid not in referenced, (phase, "incomplete live content", cid)
                incomplete_unreferenced.append(cid)
            for s in ss:
                end = s["offset"] + (s["length"]+4095)//4096*4096
                assert 0 <= s["offset"] < end <= self.zone_size
                if content["status"] == "committed":
                    assert end <= physical[s["zone"]]
                covered[s["zone"]].append((s["offset"], min(end, physical[s["zone"]])))
        orphan = {}
        for n, intervals in covered.items():
            total, end = 0, 0
            for start, stop in sorted(intervals):
                assert start >= end, (phase, "overlapping ledger", n)
                total += max(0, stop-start)
                end = max(end, stop)
            orphan[n] = physical[n] - total
        cache = {p.name:p.stat().st_size for p in self.cache_root.iterdir() if p.is_file() and p.name != "zonevaultd.lock"}
        def safe(v):
            if isinstance(v, bytes): return v.hex()
            if isinstance(v, dict): return {k:safe(x) for k,x in v.items()}
            if isinstance(v, list): return [safe(x) for x in v]
            return v
        result = safe({"phase":phase, "integrity":"ok", "verified":checks, "contents":list(contents.values()),
            "segments":segments, "queue":tasks, "cache":cache, "failureMessages":messages, "zoneBytes":physical, "unledgeredBytes":orphan, "sqliteBundle":bundle,
            "incompleteUnreferencedContents":incomplete_unreferenced})
        self.observations.append(result)
        return result

    def verify_http(self):
        results = []
        for c in self.clients:
            for row in c.files():
                expected = self.baseline[row["name"]]
                status, body = c.request("GET", "/files/"+row["id"]+"/content")
                assert status == 200 and len(body) == expected["bytes"] and digest(body) == expected["sha256"]
                results.append({"name":row["name"], "bytes":len(body), "sha256":digest(body)})
        self.observations.append({"phase":"http-download", "verified":results})

    def restart(self):
        self.disarm()
        self.arm("startup.ready")
        self.start(barrier=True)
        self.disarm()
        self.drain()

    def cleanup(self, remove=True):
        self.disarm()
        if self.proc is None:
            self.start()
        self.drain()
        # 先按账本读回回收站，再正常还原并 HTTP 下载，防止还原掩盖引用保护问题。
        for c in self.clients:
            trash = c.api("GET", "/files/trash?pageSize=200")["items"]
            if trash:
                c.api("POST", "/files/trash/restore", {"ids":[n["id"] for n in trash]})
        self.verify_http()
        for c in self.clients:
            ids = [n["id"] for n in c.files()]
            if ids:
                c.api("POST", "/files/batch/delete", {"ids":ids}, 204)
            c.api("POST", "/files/trash/empty", want=204)
        gc = self.clients[0].gc()
        assert gc["status"] == 200 and not any(x.get("failed") for x in gc["events"]), gc
        self.baseline.clear()
        final = self.snapshot("cleaned")
        assert not final["queue"] and not final["cache"] and sum(final["zoneBytes"].values()) == 0 and not final["contents"]
        self.stop()
        self.restart()
        budget = next(o["event"]["detail"] for o in reversed(self.observations) if o["phase"] == "startup-budget")
        assert budget["remaining"] == budget["max"] == self.cache_budget
        self.stop()
        shutil.copyfile(self.root / "fault-events.jsonl", self.out / "fault-events.jsonl")
        guards, resets = {}, 0
        for line in (self.root / "fault-events.jsonl").read_text().splitlines():
            event = json.loads(line)
            point, detail = event["point"], event["detail"]
            if point == "gc.zone-references":
                guards[detail["zone"]] = detail["count"] == 0
            elif point == "rollback.zone-references":
                guards[detail["zone"]] = not detail["otherReferences"]
            elif point == "zone.reset":
                assert guards.pop(detail["zone"], False), "Reset lacks an immediately preceding safe reference check"
                resets += 1
        if remove:
            shutil.rmtree(self.root)
            self.lock.close()
        return {"fixtureRemoved":not self.root.exists(), "queue":0, "cacheBytes":0, "zoneBytes":0, "cacheRemaining":self.cache_budget, "guardedResetAttempts":resets}


def cases():
    values = []
    for mid, point, hit, size in [
        ("M02", "cache.staged", 1, 0), ("M02", "cache.renamed", 1, 0),
        ("M03", "queue.committed", 1, 0), ("M05", "content.pending", 1, 0),
        ("M05", "segment.inserted", 1, 0), ("M05", "segment.inserted", 2, 0),
        ("M06", "zone.write", 1, 4096), ("M06", "zone.appended", 1, 0), ("M06", "zone.appended", 2, 0),
        ("M08", "content.committed", 1, 0), ("M08", "file.published", 1, 0), ("M09", "cache.removed", 1, 0)]:
        values.append(dict(matrix=mid, point=point, hit=hit, size=size, action="kill", gc=False))
    for mid, point, hit, size in [("M14","zone.write",1,4096), ("M14","gc.before-switch",1,0),
        ("M15","gc.switched",1,0), ("M15","gc.switched",2,0), ("M16","gc.dead-deleted",1,0),
        ("M16","zone.reset",1,0), ("M16","zone.reset.done",1,0)]:
        values.append(dict(matrix=mid, point=point, hit=hit, size=size, action="kill", gc=True))
    for mid, point, action, size, hit, gc in [
        ("M01","cache.write","enospc",1024,1,False), ("M01","cache.write","eio",0,1,False),
        ("M06","zone.write","eio",0,1,False), ("M06","zone.write","eio",4096,1,False),
        ("M06","zone.write","eio",61440,1,False), ("M06","zone.write","short",4096,1,False),
        ("M06","zone.write","eio",4096,2,False), ("M14","zone.write","eio",4096,1,True),
        ("M15","gc.before-switch","eio",0,1,True), ("M16","zone.reset","eio",0,1,True)]:
        values.append(dict(matrix=mid, point=point, hit=hit, size=size, action=action, gc=gc))
    values += [
        dict(matrix="M14",point="zone.read",hit=1,size=0,action="eio",gc=True),
        dict(matrix="M03",point="content.pending",hit=1,size=0,action="kill",gc=False,sharing=True),
        dict(matrix="M10",point="cache.orphan-remove",hit=1,size=0,action="eio",gc=False,startupError=True),
        dict(matrix="M06",point="zone.write",hit=1,size=4096,action="eio",gc=False,zeroOffset=True),
        dict(matrix="M14",point="zone.write",hit=2,size=4096,action="eio",gc=True),
    ]
    for i, value in enumerate(values, 1):
        value["id"] = f'{i:02}-{value["matrix"]}-{value["point"]}-{value["action"]}-{value["hit"]}'
    return values


def run_case(binary, out, case):
    out.mkdir(parents=True)
    f = Fixture(binary, out)
    record = {"case":case, "environment":"ordinary-file synthetic zones", "faultSource":"SIGKILL" if case["action"] == "kill" else "software injection", "result":"fail"}
    try:
        f.prepare()
        if case.get("zeroOffset"):
            f.upload("padding.bin", b"P"*61440)
        f.baseline["new.bin"] = {"bytes":65537, "sha256":digest(b"N"*65537), "owner":0}
        f.arm(case["point"], case["action"], case["hit"], case["size"])
        if case.get("startupError"):
            f.stop()
            (f.root / "upload-cache/stage-orphan").write_bytes(b"uncommitted orphan")
            try:
                f.start()
            except RuntimeError:
                assert f.proc.poll() == 1
            else:
                raise AssertionError("startup listened despite failed orphan cleanup")
            record["hit"] = f.hit()
            assert (f.root / "upload-cache/stage-orphan").is_file()
            f.stop()
            f.restart()
        else:
            inject_request(f, case, record)
        recovered = f.snapshot("recovered")
        expected_messages = int(not case["gc"] and (case["point"] == "file.published" or (case["point"] == "zone.write" and case["action"] != "kill")))
        assert len(recovered["failureMessages"]) == expected_messages, (case, recovered["failureMessages"])
        f.verify_http()
        names = {n["name"] for n in f.clients[0].files()}
        expected_publication = not case["gc"] and case["action"] == "kill" and case["point"] not in ("cache.staged","cache.renamed")
        assert ("new.bin" in names) == expected_publication, (case, names)
        if case.get("sharing"):
            assert "sibling.bin" in names and "other.bin" in {n["name"] for n in f.clients[1].files()}
        # 显式 GC 后再核对，启动自身不能代替手动回收孤儿。
        gc = f.clients[0].gc()
        assert gc["status"] == 200 and not any(x.get("failed") for x in gc["events"]), gc
        record["manualGC"] = gc
        f.snapshot("after-manual-gc")
        f.verify_http()
        record["cleanup"] = f.cleanup()
        record["result"] = "pass"
    except BaseException as e:
        record["error"] = repr(e)
        record["retainedFixture"] = str(f.root)
        f.stop()
        raise
    finally:
        record.update(observations=f.observations, processes=f.processes)
        write_json(out / "result.json", record)
    return record


def inject_request(f, case, record):
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        request = pool.submit(f.clients[0].gc if case["gc"] else lambda:f.clients[0].upload("new.bin", b"N"*65537))
        event = f.hit()
        record["hit"] = event
        if case.get("sharing"):
            for owner,name in [(0,"sibling.bin"),(1,"other.bin")]:
                status,_ = f.clients[owner].upload(name,b"N"*65537)
                assert status == 202
                f.baseline[name] = {"bytes":65537,"sha256":digest(b"N"*65537),"owner":owner}
        if case["action"] == "kill":
            # 屏障使被测调用保持静止；只读快照不会执行对账或 GC。
            before = f.snapshot("at-barrier")
            if case["point"] == "zone.reset":
                zone = event["detail"]["zone"]
                assert not any(s["zone"] == zone for s in before["segments"]), "Reset with ledger references"
            f.stop(signal.SIGKILL)
            f.snapshot("after-kill-before-reconcile", copied=True)
        try:
            result = request.result(timeout=20)
            record["request"] = result if case["gc"] else {"status":result[0], "body":result[1].decode(errors="replace")}
        except (OSError, urllib.error.URLError, http.client.HTTPException) as e:
            assert case["action"] == "kill", str(e)
            record["request"] = {"interrupted":type(e).__name__}
    if case["action"] == "kill":
        f.restart()
    else:
        f.disarm()
        f.drain()

def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--binary", type=Path, default=Path("build/zonevaultd-fault"))
    p.add_argument("--out", type=Path, required=True)
    p.add_argument("--case", help="只执行指定编号，例如 01；缺省执行全部")
    args = p.parse_args()
    binary, out = args.binary.resolve(), args.out.resolve()
    assert binary.is_file()
    out.mkdir(parents=True, exist_ok=True)
    # 和其它专项共用锁，但不删除锁 inode、不终止任何外部进程。
    with open("/srv/cache/zonevault-performance.lock", "a+") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        results = []
        for case in cases():
            if args.case and not case["id"].startswith(args.case + "-"):
                continue
            print("RUN", case["id"], flush=True)
            r = run_case(binary, out / case["id"], case)
            results.append({"id":case["id"], "result":r["result"], "cleanup":r["cleanup"]})
            print("PASS", case["id"], flush=True)
        assert results, "no matching case"
        write_json(out / "summary.json", {"binarySHA256":digest(binary.read_bytes()), "source":"software injection and real process SIGKILL; no hardware fault or power loss", "cases":results})


if __name__ == "__main__":
    main()
