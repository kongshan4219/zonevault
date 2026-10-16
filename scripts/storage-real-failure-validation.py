#!/usr/bin/env python3
"""Issue #33 M17/M18：只验证仓库已授权的固定 HM-SMR 盘；禁止与外部实例并行。

需事先构建 zvfault,zvreal 专项服务和 storage-real-append。运行前先检查脚本及设备授权。
只在父子管道屏障处 remount 授权盘；失败保留自己的 fixture，恢复本次改变的挂载状态。
"""
import argparse
import concurrent.futures
from contextlib import closing
import fcntl
import hashlib
import importlib.util
import json
import os
import re
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time

spec = importlib.util.spec_from_file_location("synthetic_fault", Path(__file__).with_name("storage-failure-validation.py"))
base = importlib.util.module_from_spec(spec)
spec.loader.exec_module(base)
MOUNT = Path("/mnt/smr/sda")
BY_ID = Path("/dev/disk/by-id/wwn-0x5000cca274c1e7e1")
DEVICE_ID = "naa.5000cca274c1e7e1"
ZONE = 256 * 1024**2
LIMIT = 8


def command(args):
    p = subprocess.run(args, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=30)
    assert p.returncode == 0, (args, p.returncode, p.stderr)
    return p.stdout


def inspect_host():
    # 只读所有权核对，不读用户配置或业务库，不向其它实例发信号。
    dev = str(BY_ID.resolve(strict=True))
    attrs = {name:(Path('/sys/class/block')/Path(dev).name/name).read_text().strip()
             for name in ['device/wwid','device/serial','device/model','queue/zoned','queue/chunk_sectors','queue/nr_zones']}
    assert attrs == {'device/wwid':DEVICE_ID,'device/serial':'VFG45YYC','device/model':'HSH721414ALN6M0',
                     'queue/zoned':'host-managed','queue/chunk_sectors':str(ZONE//512),'queue/nr_zones':'52156'}, attrs
    assert not list((Path('/sys/class/block')/Path(dev).name/'holders').iterdir())
    mounts = [line.split() for line in Path('/proc/mounts').read_text().splitlines()]
    targets = [m for m in mounts if m[0] == dev]
    assert len(targets) == 1 and targets[0][1:3] == [str(MOUNT),'zonefs'], targets
    st = MOUNT.stat()
    assert st.st_dev == os.stat(dev).st_rdev
    processes, handles = [], []
    for proc in Path('/proc').iterdir():
        if not proc.name.isdigit(): continue
        try:
            exe = os.readlink(proc/'exe')
            if Path(exe).name.startswith(('zonevaultd','zonewrite.test','storage-real-append','fio')):
                processes.append({'pid':int(proc.name),'exe':exe})
            for link in list((proc/'fd').iterdir()) + [proc/'cwd', proc/'root']:
                try:
                    s = link.stat()
                    if s.st_dev == st.st_dev or (s.st_mode & 0o170000 == 0o060000 and s.st_rdev == os.stat(dev).st_rdev):
                        info = (proc/'fdinfo'/link.name).read_text() if link.parent.name == 'fd' else ''
                        handles.append({'pid':int(proc.name),'fd':link.name,'target':os.readlink(link),'info':info})
                except (FileNotFoundError, ProcessLookupError): pass
        except (FileNotFoundError, ProcessLookupError): pass
    return {'utc':time.strftime('%Y-%m-%dT%H:%M:%SZ',time.gmtime()),'device':dev,'stableIdentity':attrs,
            'mount':targets[0],'processes':processes,'handles':handles}


def check_host(allowed=()):
    data = json.loads(command(['sudo','-n','python3',str(Path(__file__).resolve()),'--inspect']))
    assert all(p['pid'] in allowed for p in data['processes']+data['handles']), data
    # GC 在目标 OpenFile 前仍持有自己的源只读句柄；只读 remount 允许该句柄，禁止任何写句柄。
    for handle in data['handles']:
        flags=re.search(r'^flags:\s+([0-7]+)$',handle['info'],re.M)
        assert flags and int(flags[1],8)&os.O_ACCMODE==os.O_RDONLY and handle['target'].startswith(str(MOUNT)+'/seq/'), ('unexpected zone handle at barrier',handle)
    return data


def zone_sizes():
    result = {int(p.name):p.stat().st_size for p in (MOUNT/'seq').iterdir()}
    assert len(result) == 51632
    assert not any(n >= LIMIT and size for n,size in result.items()), 'writes outside reserved eight zones'
    return {n:size for n,size in result.items() if size}


class RealFixture(base.Fixture):
    device_id, zone_size, zone_numbers, cache_budget = DEVICE_ID, ZONE, range(LIMIT), 512*1024**2

    @property
    def zone_root(self): return MOUNT

    def __init__(self, binary, out):
        assert shutil.disk_usage(base.ROOT).free >= 8*1024**3
        assert not zone_sizes(), 'pre-existing zone contents: stop and determine owner'
        self.root = Path(tempfile.mkdtemp(prefix='zvtest-real-fault-',dir=base.ROOT))
        self.lock = open(self.root/'fixture.lock','w')
        fcntl.flock(self.lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        (self.root/'fixture.owner').write_text('zonevault-sqlite-fixture-v1\n')
        (self.root/'upload-cache').mkdir()
        self.binary,self.out,self.proc = str(binary),out,None
        self.password = secrets.token_hex(24)
        # 失败后的自有 fixture 可继续清理；凭据仅在 0700 目录内，绝不归档。
        secret = self.root/'cleanup-password'
        secret.write_text(self.password)
        secret.chmod(0o600)
        self.observations,self.processes,self.baseline = [],[],{}
        self.readonly = False
        self.original = check_host()
        assert self.original['mount'][3] == 'rw,noatime,errors=remount-ro', self.original
        base.write_json(self.root/'target.json',{'mount':str(MOUNT),'device':str(BY_ID.resolve()),
            'parentPID':os.getpid(),'parentStart':Path('/proc/self/stat').read_text().split(')')[-1].split()[19]})
        with socket.socket() as s:
            s.bind(('127.0.0.1',0)); addr='127.0.0.1:'+str(s.getsockname()[1])
        base.write_json(self.root/'test-config.json',{'listen_addr':addr,'sqlite':{'path':str(self.root/'metadata.db')},
            'upload_cache':{'dir':str(self.root/'upload-cache'),'max_bytes':self.cache_budget}})
        self.clients=[base.Client('http://'+addr) for _ in range(2)]

    def snapshot(self,phase,copied=False):
        sizes = zone_sizes()
        r = super().snapshot(phase,copied)
        r['allNonemptyZones'] = sizes
        r['kernelZoneReport'] = command(['sudo','-n','blkzone','report','-o','274726912','-c',str(LIMIT),str(BY_ID.resolve())])
        pointers=re.findall(r'wptr 0x([0-9a-f]+)',r['kernelZoneReport'])
        assert len(pointers)==LIMIT
        assert all(int(p,16)*512==r['zoneBytes'][n] for n,p in enumerate(pointers)), 'kernel and zonefs write pointers disagree'
        return r

    def verify_readonly_http(self):
        results=[]
        for c in self.clients:
            for row in c.files():
                status,body=c.request('GET','/files/'+row['id']+'/content')
                payload=json.loads(body)
                assert status==503 and payload['error']['code']=='CONTENT_UNAVAILABLE', (status,payload)
                results.append({'name':row['name'],'status':status,'body':payload})
        self.observations.append({'phase':'readonly-http-device-unavailable','results':results})

    def prepare(self):
        self.start(initial=True)
        self.clients[0].api('POST','/admin/devices',{'devicePath':str(BY_ID.resolve()),'deviceId':DEVICE_ID},201)
        self.upload('active.bin',b'A'*(64*1024**2))
        trash=self.upload('trash.bin',b'T'*(8*1024**2+123))
        self.upload('tail.bin',b'L'*4097)
        self.upload('empty.bin',b'')
        self.upload('shared.bin',b'A'*(64*1024**2),1)
        filler=self.upload('filler.bin',b'F'*(ZONE-64*1024**2-(8*1024**2+4096)-8192))
        assert (MOUNT/'seq/0').stat().st_size == ZONE
        self.upload('cross-zone.bin',b'X'*(ZONE+4097))
        for ident in [trash,filler]: self.clients[0].api('DELETE','/files/'+ident,want=204)
        trash_rows=self.clients[0].api('GET','/files/trash?pageSize=200')['items']
        fid=next(n['id'] for n in trash_rows if n['name']=='filler.bin')
        self.clients[0].api('POST','/files/trash/purge',{'ids':[fid]},204)
        del self.baseline['filler.bin']
        self.snapshot('before');self.verify_http()

    def set_readonly(self):
        evidence=check_host([self.proc.pid])
        assert 'rw' in evidence['mount'][3].split(',')
        command(['sudo','-n','mount','-o','remount,ro',str(MOUNT)])
        self.readonly=True
        evidence['after']=check_host([self.proc.pid])
        assert 'ro' in evidence['after']['mount'][3].split(',')
        self.observations.append({'phase':'remount-ro','evidence':evidence})

    def restore_mount(self):
        assert self.proc is None, 'stop own instance before restoring mount'
        if self.readonly:
            before=check_host()
            command(['sudo','-n','mount','-o','remount,'+self.original['mount'][3],str(MOUNT)])
            self.readonly=False
            after=check_host()
            assert after['mount']==self.original['mount']
            self.observations.append({'phase':'restore-original-mount','before':before,'after':after})

    def recover(self):
        self.stop();self.restore_mount();self.restart()
        self.snapshot('after-restart');self.verify_http()


def m17(f, helper, record):
    f.stop()
    record['preAppendExclusive']=check_host()
    result=json.loads(command([str(helper),str(f.root)]))
    record['actualCapacityError']=result
    with open(MOUNT/'seq/3','rb') as stream:
        h=hashlib.file_digest(stream,'sha256').hexdigest()
    assert h == result['fillSHA256']
    f.snapshot('full-zone-after-rejected-append')
    f.restart();f.snapshot('after-restart');f.verify_http()


def m18(f, case, record):
    point='zone.reset' if case=='M18-reset' else 'zone.open'
    f.arm(point)
    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        work=pool.submit(f.clients[0].gc if case!='M18-upload' else lambda:f.clients[0].upload('rejected.bin',b'R'*8193))
        event=f.hit();assert event['point']==point
        record['barrier']=event
        snap=f.snapshot('before-remount-at-selected-call')
        if point=='zone.reset':
            assert not any(s['zone']==event['detail']['zone'] for s in snap['segments']), 'Reset has live references'
        f.set_readonly()
        os.write(f.gate,b'c')
        response=work.result(timeout=30)
        record['request']=response if isinstance(response,dict) else {'status':response[0],'body':response[1].decode()}
    f.disarm();f.drain()
    snap=f.snapshot('readonly-after-failed-call');f.verify_readonly_http()
    events=[json.loads(line) for line in (f.root/'fault-events.jsonl').read_text().splitlines()]
    failures=[e for e in events if e['point']==point+'.failed']
    assert len(failures)==1 and failures[0]['detail']['errno']==30, failures
    record['actualEROFS']=failures[0]
    if case=='M18-upload':
        assert 'rejected.bin' not in {n['name'] for n in f.clients[0].files()}
        assert len(snap['failureMessages'])==1 and not snap['queue'] and not snap['cache']
        # 只读已在分配前可见时，第二个任务应保留队列和计费缓存，恢复后正常消费。
        body=b'Q'*12345
        status,_=f.clients[0].upload('held.bin',body);assert status==202
        f.baseline['held.bin']={'bytes':len(body),'sha256':base.digest(body),'owner':0}
        time.sleep(2)
        # 通用基线检查只允许特定新任务暂不可见，暂移除未发布清单项再核对账本。
        expected=f.baseline.pop('held.bin')
        held=f.snapshot('readonly-queued-before-restart')
        f.baseline['held.bin']=expected
        assert len(held['queue'])==1 and sum(held['cache'].values())==len(body)
        assert held['queue'][0]['path']=='/held.bin'
        assert '需要恰好一个 status=ok' in (f.out/'server.log').read_text(), 'worker has not observed read-only device'
        record['retainedQueue']=held['queue']
    else:
        assert response['status']==200 and any(e.get('failed') for e in response['events']), response
        assert not any(e.get('reclaimed',0) or e.get('bytesReclaimed',0) for e in response['events']), response
    # 下一次启动屏障时 held.bin 尚未发布，复用通用判定器允许的 new.bin 名称不适用于本例。
    expected=f.baseline.pop('held.bin',None)
    f.stop();f.restore_mount()
    if expected:
        f.arm('startup.ready');f.start(barrier=True);f.disarm()
        f.baseline['held.bin']=expected;f.drain()
        f.snapshot('after-restart');f.verify_http()
    else:
        f.restart();f.snapshot('after-restart');f.verify_http()


def run_case(binary,helper,out,case):
    out.mkdir()
    f=RealFixture(binary,out)
    record={'case':case,'result':'fail','faultSource':'actual kernel zonefs error','powerLoss':False,'sigkill':False,'preflight':f.original}
    try:
        f.prepare()
        if case=='M17-capacity':m17(f,helper,record)
        else:m18(f,case,record)
        record['recoveryManualGC']=f.clients[0].gc()
        assert record['recoveryManualGC']['status']==200 and not any(e.get('failed') for e in record['recoveryManualGC']['events'])
        f.snapshot('after-recovery-manual-gc');f.verify_http()
        record['cleanup']=f.cleanup()
        assert not zone_sizes()
        record['postflight']=check_host()
        record['result']='pass'
    except BaseException as e:
        record['error']=repr(e);record['retainedFixture']=str(f.root)
        # 屏障放行只作用于本轮子进程；失败现场保留，先停自己的实例再恢复本次挂载改变。
        if f.proc is not None:
            f.disarm()
            try:os.write(f.gate,b'c')
            except (BrokenPipeError,OSError):pass
            f.stop()
        f.restore_mount()
        raise
    finally:
        record.update(observations=f.observations,processes=f.processes)
        base.write_json(out/'result.json',record)
    return record


def cleanup_retained(binary,out,result_path):
    old=json.loads(result_path.read_text())
    root=Path(old['retainedFixture'])
    assert root.parent==base.ROOT and root.name.startswith('zvtest-real-fault-') and root.resolve()==root
    assert (root/'fixture.owner').read_text()=='zonevault-sqlite-fixture-v1\n'
    host=check_host()
    assert host['mount'][3]=='rw,noatime,errors=remount-ro'
    with open(root/'fixture.lock','a+') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        target=json.loads((root/'target.json').read_text())
        assert not Path('/proc',str(target['parentPID'])).exists(), 'original controller is still running'
        target.update(parentPID=os.getpid(),parentStart=Path('/proc/self/stat').read_text().split(')')[-1].split()[19])
        base.write_json(root/'target.json',target)
        f=RealFixture.__new__(RealFixture)
        f.root,f.lock,f.binary,f.out,f.proc=root,lock,str(binary),out,None
        f.password=(root/'cleanup-password').read_text()
        f.observations,f.processes,f.readonly,f.original=[],[],False,host
        baseline=next(o['verified'] for o in old['observations'] if o['phase']=='before')
        f.baseline={x['name']:{**x,'owner':int(x['name']=='shared.bin')} for x in baseline}
        cfg=json.loads((root/'test-config.json').read_text())
        f.clients=[base.Client('http://'+cfg['listen_addr']) for _ in range(2)]
        try:
            f.disarm();f.start();f.snapshot('retained-before-cleanup');f.verify_http()
            cleaned=f.cleanup()
            assert not zone_sizes()
            base.write_json(out/'cleanup.json',{'sourceResultSHA256':base.digest(result_path.read_bytes()),'cleanup':cleaned,'observations':f.observations,'processes':f.processes,'postflight':check_host()})
        finally:
            f.stop()


def main():
    if sys.argv[1:]==['--inspect']:
        print(json.dumps(inspect_host()));return
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary',type=Path,required=True)
    parser.add_argument('--helper',type=Path,required=True)
    parser.add_argument('--out',type=Path,required=True)
    parser.add_argument('--case',choices=['M17-capacity','M18-upload','M18-gc-write','M18-reset'])
    parser.add_argument('--cleanup-result',type=Path,help='仅继续清理本脚本失败记录所指的独立 fixture；不重新注入故障')
    args=parser.parse_args()
    out=args.out.resolve();out.mkdir(parents=True,exist_ok=False)
    binary,helper=args.binary.resolve(),args.helper.resolve()
    with open('/srv/cache/zonevault-performance.lock','a+') as lock, open('/srv/cache/zonevault-authorized-device.lock','a+') as device_lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB);fcntl.flock(device_lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        base.write_json(out/'preflight.json',check_host())
        if args.cleanup_result:
            cleanup_retained(binary,out,args.cleanup_result.resolve())
            print('RETAINED FIXTURE CLEANED',flush=True)
            return
        assert not zone_sizes()
        results=[]
        for case in [args.case] if args.case else ['M17-capacity','M18-upload','M18-gc-write','M18-reset']:
            print('RUN',case,flush=True)
            r=run_case(binary,helper,out/case,case)
            results.append({'case':case,'result':r['result'],'cleanup':r['cleanup']})
            print('PASS',case,flush=True)
        base.write_json(out/'summary.json',{'binarySHA256':base.digest(binary.read_bytes()),'helperSHA256':base.digest(helper.read_bytes()),'cases':results,'postflight':check_host()})

if __name__=='__main__':main()
