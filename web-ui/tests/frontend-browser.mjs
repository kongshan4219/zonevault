import assert from 'node:assert/strict';
import http from 'node:http';
import { readFile, mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
// 浏览器驱动由验证环境提供，不新增产品或测试运行时依赖。
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');
const baseline = process.env.ZV_BASELINE === '1';
const uploadNegative = process.env.ZV_UPLOAD_NEGATIVE === '1';
const root = path.resolve(process.env.ZV_DIST || 'internal/webui/dist');
const out = path.resolve(`build/frontend-evidence/${uploadNegative ? 'upload-negative' : baseline ? 'baseline' : 'fixed'}`);
await mkdir(out, { recursive: true });
const node = (id, name = `${id}.txt`, type = 'file') => ({ id, name, type, sizeBytes: 100, modifiedAt: '2026-01-01T00:00:00Z', share: null });
let requests = [], holds = [], hold = () => false, list = () => ({ items: [], total: 0 }), gcMode = 'disconnect', running = false, mutations = [], holdMutation = false, holdUpload = false;
let holdUsage = false, failUsage = false;
const usage = () => ({ available: true, gcInProgress: running, devicePath: 'synthetic-device', totalZones: 10, idleZones: 2, partialZones: 4, fullZones: 4, reclaimableZones: 2, reclaimableBytes: 100, invalidZones: 2, invalidBytes: 100 });
const json = (res, data, status = 200) => { res.writeHead(status, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(data)); };
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://localhost');
  if (!url.pathname.startsWith('/api/')) {
    try { const file = url.pathname.startsWith('/assets/') ? url.pathname.slice(1) : 'index.html'; const buf = await readFile(path.join(root, file)); res.setHeader('Content-Type', file.endsWith('.js') ? 'text/javascript' : file.endsWith('.css') ? 'text/css' : 'text/html'); res.end(buf); } catch { res.writeHead(404); res.end(); }
    return;
  }
  let body = ''; for await (const chunk of req) body += chunk;
  const record = { method: req.method, path: url.pathname, query: Object.fromEntries(url.searchParams), body: body ? JSON.parse(body) : null };
  requests.push(record);
  if (url.pathname === '/api/v1/auth/session') return json(res, { username: 'synthetic-reviewer', isAdmin: true, isSuperAdmin: true, mustChangePassword: false });
  if (url.pathname === '/api/v1/files' && req.method === 'GET') {
    const parentId = url.searchParams.get('parentId');
    const folder = parentId ? { id: parentId, name: parentId, parentId: null } : null;
    const data = { folder, breadcrumbs: folder ? [folder] : [], ...list(url.searchParams) };
    if (hold(url.searchParams)) { holds.push({ res, data, record }); return; }
    return json(res, data);
  }
  if (url.pathname === '/api/v1/files/stats') return json(res, { usedBytes: 200 });
  if (url.pathname === '/api/v1/admin/overview') return json(res, { devices: { total: 1, ok: 1, abnormal: 0 }, users: { total: 1, active: 1, disabled: 0, locked: 0 }, files: { total: 2 }, storage: { logicalBytes: 100, physicalBytes: 100 }, uploadQueue: { taskCount: 0, pendingBytes: 0 }, trash: { itemCount: 0, bytes: 0 } });
  if (url.pathname === '/api/v1/admin/zones/usage') {
    const data = usage();
    if (holdUsage) { holds.push({ res, data, record }); return; }
    return json(res, failUsage ? { error: { code: 'MOCK_ERROR', message: 'synthetic failure' } } : data, failUsage ? 500 : 200);
  }
  if (url.pathname === '/api/v1/admin/gc/deep/candidates') return json(res, { available: true, candidateZones: 2, estimatedBytes: 100 });
  if (/\/gc\/(run|deep\/run)$/.test(url.pathname)) {
    const deep = url.pathname.includes('/deep/'); running = true;
    res.writeHead(200, { 'Content-Type': 'application/x-ndjson' });
    res.write('{"type":"progress","done":1,"total":2}\n');
    setTimeout(() => {
      if (gcMode === 'disconnect') return res.destroy();
      if (gcMode === 'eof') return res.end();
      running = false;
      const terminal = deep ? { type: 'result', reclaimed: gcMode === 'failure' ? 0 : 2, bytesReclaimed: 100, failed: gcMode === 'failure', errorMessage: 'synthetic failure' } : gcMode === 'failure' ? { type: 'error', code: 'IO_ERROR', message: 'synthetic failure', zonesReclaimed: 0, bytesReclaimed: 0 } : { type: 'result', zonesReclaimed: 2, bytesReclaimed: 100 };
      res.end(JSON.stringify(terminal)+'\n');
    }, 180);
    return;
  }
  if (url.pathname === '/api/v1/files/upload/commit') { mutations.push(record); const data={name:record.body.name,parentId:record.body.parentId,sizeBytes:4}; if(holdUpload) holds.push({res,record,data}); else json(res,data); return; }
  if (req.method !== 'GET') {
    mutations.push(record);
    if (url.pathname.endsWith('/share') && req.method === 'POST') {
      const id = url.pathname.split('/').at(-2); const item = node(id);
      const data = { ...item, share: { url: 'http://synthetic.invalid/never-opened', expiresAt: record.body?.expiresAt ?? null } };
      if (holdMutation) { holds.push({res,data,record}); return; }
      return json(res, data);
    }
    return json(res, {});
  }
  if (url.pathname.includes('/buckets')) return json(res, { items: [] });
  if (url.pathname.includes('notifications')) return json(res, { items: [], unreadCount: 0 });
  return json(res, { items: [], total: 0 });
});
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM || '/usr/bin/chromium', headless: true, args: ['--no-sandbox'] });
const results = [];
const wait = ms => new Promise(r => setTimeout(r, ms));
let page;
const row = name => page.locator('tbody tr').filter({ has: page.locator('.entry-name', { hasText: name }) });
const button = name => page.getByRole('button', { name, exact: true });
async function visible(text) { await page.getByText(text, { exact: false }).first().waitFor(); }
async function release(fail = false) { const pending = holds.splice(0); for (const h of pending) json(h.res, fail ? { error: { code: 'MOCK_ERROR', message: 'synthetic failure' } } : h.data, fail ? 500 : 200); await wait(150); }
async function shot(name) { await page.screenshot({ path: `${out}/${name}.png`, fullPage: true }); }
async function topDialog() { assert.equal(await page.locator('.dialog-panel').evaluate(el => { const r=el.getBoundingClientRect(); return el.contains(document.elementFromPoint(r.x+r.width/2,r.y+30)); }), true); }
async function run(name, fn, timezoneId = 'Asia/Shanghai') {
  if (uploadNegative && !name.startsWith("upload-query-")) return;
  if (baseline && name.startsWith("upload-")) return;
  requests=[]; mutations=[]; holds=[]; hold=()=>false; holdMutation=false; holdUpload=false; holdUsage=false; failUsage=false; running=false; gcMode='disconnect';
  // 显式设置浏览器时区，避免宿主时区改变自定义分享时间的预期值。
  const context = await browser.newContext({ viewport: { width: 1400, height: 1000 }, serviceWorkers: 'block', timezoneId });
  // 白名单确保即使测试配置错误也不会连接任何业务或公开分享地址。
  await context.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
  page = await context.newPage(); page.setDefaultTimeout(5000);
  let error = null;
  try { await fn(); } catch (e) { error = e.message; }
  await shot(name).catch(()=>{});
  results.push({ name, timezoneId, passed: !error, error, requests: [...requests], mutations: [...mutations] });
  console.log(`${error ? 'FAIL' : 'PASS'} ${name}${error ? ': '+error.split('\n')[0] : ''}`);
  for (const h of holds) h.res.destroy();
  await context.close();
}
for (const variant of ['search','sort','size']) await run(`upload-query-${variant}`,async()=>{
  hold=p=>!p.has('page');
  const current = p => p.get('search')==='new'?'new':p.get('sortDir')==='desc'?'sorted':p.get('pageSize')==='10'?'small':'old';
  list=p=> !p.has('page') ? {items:[node('uploaded','upload.txt')],total:1} : {items:[node('current-'+current(p),current(p)+'.txt')],total:120};
  await page.goto(origin); await visible('old.txt');
  await page.locator('input[type=file]:not([webkitdirectory])').setInputFiles({name:'upload.txt',mimeType:'text/plain',buffer:Buffer.from('mock')});
  for(let i=0;i<50&&!holds.length;i++) await wait(20);
  assert.equal(holds.length,1);
  if(variant==='search') await page.getByLabel('搜索当前文件夹',{exact:true}).fill('new');
  if(variant==='sort') await page.getByLabel('排序方式').selectOption('name-desc');
  if(variant==='size') await page.getByLabel('每页条数').selectOption('10');
  const name={search:'new',sort:'sorted',size:'small'}[variant];
  await visible(name+'.txt'); await page.getByLabel('选择 '+name+'.txt',{exact:true}).check();
  const before=requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length;
  await release();
  for(let i=0;i<50&&requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length===before;i++) await wait(20);
  await wait(100);
  const query=requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).at(-1).query;
  assert.equal(query.search,variant==='search'?'new':undefined);
  assert.equal(query.sortDir,variant==='sort'?'desc':'asc');
  assert.equal(query.pageSize,variant==='size'?'10':'50');
  assert.equal(await page.locator('tbody .entry-name').innerText(),name+'.txt');
  assert.equal(await page.locator('.selection-count').count(),0);
  await row(name+'.txt').getByRole('button',{name:'删除',exact:true}).click(); await topDialog(); await button('确认删除').click(); await wait(80);
  assert.equal(mutations.at(-1).path,'/api/v1/files/current-'+name);
});
const folderList = p => ({ items: p.get('parentId') ? [node(p.get('parentId')+'-file','report.txt')] : [node('A','A','folder'),node('B','B','folder')], total: p.get('parentId') ? 1 : 2 });
await run('list-race', async () => {
  list=folderList; hold=p=>p.get('parentId')==='A';
  await page.goto(origin); await button('A').click(); await wait(50);
  await page.locator('.breadcrumb').getByRole('button').first().click(); await button('B').click(); await visible('report.txt');
  await release(); await row('report.txt').getByRole('button', {name:'重命名/移动',exact:true}).click(); await topDialog(); await visible('/B/report.txt'); await shot('list-race-confirm'); await button('取消').click();
  await row('report.txt').getByRole('button',{name:'删除',exact:true}).click(); await topDialog(); await button('确认删除').click(); await wait(150);
  assert.equal(mutations.at(-1)?.path, '/api/v1/files/B-file');
});
await run('selection-refresh', async () => {
  list=p=>({items: p.get('page')==='2' ? [node('f51','file-051.txt'),node('f52','file-052.txt')] : Array.from({length:50},(_,i)=>node(`f${i+1}`,`file-${String(i+1).padStart(3,'0')}.txt`)),total:52});
  await page.goto(origin); await button('下一页').click(); await page.getByLabel('选择 file-051.txt',{exact:true}).check(); await page.getByLabel('选择 file-052.txt',{exact:true}).check();
  await row('file-051.txt').getByRole('button',{name:'重命名/移动',exact:true}).click(); await page.getByLabel('新名称',{exact:true}).fill('renamed.txt'); await button('确认移动').click(); await visible('file-001.txt');
  assert.equal(await page.locator('.selection-count').count(),0);
  assert.equal(mutations.some(r=>r.path.includes('/batch/')),false);
});
await run('custom-share', async () => {
  list=()=>({items:[node('file'),node('folder','folder','folder')],total:2}); await page.goto(origin);
  await row('file.txt').getByRole('button',{name:'分享',exact:true}).click(); await page.locator('#shareExpirySelect').selectOption('custom'); await button('生成链接').click(); await wait(100);
  assert.equal(mutations.length,0); await visible('请选择有效且晚于当前时间'); await topDialog();
});
await run('gc-network', async () => {
  await page.goto(origin+'/admin'); await button('手动回收空间').click(); await visible('连接中断，无法确认执行结果');
  assert.equal(await button('已有 GC 在执行中').first().isDisabled(),true);
  assert.equal(requests.filter(r=>r.path.endsWith('/zones/usage')).length>=2,true);
});
if (!baseline) {
  for (const destination of ['folder','unmount','failure']) await run(`upload-lifecycle-${destination}`,async()=>{
    holdUpload=true;
    list=p=>!p.has('page')?{items:[node('uploaded','upload.txt')],total:1}:p.get('parentId')?{items:[node('inside')],total:1}:{items:[node('A','A','folder'),node('root')],total:2};
    await page.goto(origin+'/admin'); await button('返回我的文件').click(); await visible('root.txt');
    await page.locator('input[type=file]:not([webkitdirectory])').setInputFiles({name:'upload.txt',mimeType:'text/plain',buffer:Buffer.from('mock')});
    for(let i=0;i<50&&!holds.length;i++) await wait(20); assert.equal(holds.length,1);
    if(destination==='folder') { await button('A').click(); await visible('inside.txt'); }
    if(destination==='unmount') { await page.goBack(); await visible('看板'); }
    if(destination==='failure') { await page.getByLabel('搜索当前文件夹',{exact:true}).fill('new'); await wait(400); }
    const before=requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length;
    await release(destination==='failure'); await wait(250);
    assert.equal(requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length,before);
    if(destination==='folder') assert.equal(await page.locator('tbody .entry-name').innerText(),'inside.txt');
    if(destination==='failure') assert.equal(await page.getByLabel('搜索当前文件夹',{exact:true}).inputValue(),'new');
  });
  for (const action of ['move','delete']) await run(`selection-refresh-${action}`,async()=>{
    list=p=> !p.has('page') ? {items:p.get('parentId')?[]:[node('dest','Archive','folder')],total:1} : {items:p.get('page')==='2'?[node('f51','file-051.txt'),node('f52','file-052.txt')]:Array.from({length:50},(_,i)=>node(`f${i+1}`,`file-${String(i+1).padStart(3,'0')}.txt`)),total:52};
    await page.goto(origin); await button('下一页').click(); await page.getByLabel('选择 file-051.txt',{exact:true}).check(); await page.getByLabel('选择 file-052.txt',{exact:true}).check();
    await row('file-051.txt').getByRole('button',{name:action==='move'?'重命名/移动':'删除',exact:true}).click();
    if(action==='move') { await page.locator('.dialog-panel').getByRole('button',{name:'Archive',exact:true}).click(); await button('确认移动').click(); } else await button('确认删除').click();
    await visible('file-001.txt'); assert.equal(await page.locator('.selection-count').count(),0); assert.equal(mutations.length,1); assert.equal(mutations[0].path.includes('f51'),true); if(action==='move') assert.equal(mutations[0].body.parentId,'dest');
  });
  for (const failure of [false,true]) await run(`stale-directory-${failure?'failure':'success'}`, async()=>{
    list=folderList; hold=p=>p.get('parentId')==='A'; await page.goto(origin); await button('A').click(); await wait(40); await page.locator('.breadcrumb').getByRole('button').first().click(); await button('B').click(); await visible('report.txt'); await release(failure); assert.equal(await page.locator('tbody tr').count(),1); await row('report.txt').getByRole('button',{name:'删除',exact:true}).click(); await button('确认删除').click(); await wait(100); assert.equal(mutations.at(-1)?.path,'/api/v1/files/B-file');
  });
  for (const kind of ['page','search','sort','append']) for (const fail of [false,true]) await run(`stale-${kind}-${fail?'failure':'success'}`, async()=>{
    list=p=>({items:[node(p.get('search')==='new'?'new':p.get('sortDir')==='desc'?'sorted':p.get('page')==='2'?'old-page':'initial')],total:100});
    await page.goto(origin); await visible('initial.txt');
    if (kind==='append') { await page.getByText('分页',{exact:true}).click(); await visible('initial.txt'); }
    hold=p=> kind==='search' ? p.get('search')==='old' : kind==='sort' ? p.get('sortDir')==='desc' && !p.get('search') : p.get('page')==='2';
    if(kind==='page') await button('下一页').click();
    if(kind==='search') { await page.getByLabel('搜索当前文件夹',{exact:true}).fill('old'); await wait(400); }
    if(kind==='sort') await page.getByLabel('排序方式').selectOption('name-desc');
    if(kind==='append') { await button('加载更多').click(); }
    await wait(80); assert.ok(holds.length>0);
    await page.getByLabel('搜索当前文件夹',{exact:true}).fill('new'); await visible('new.txt');
    await release(fail); assert.equal(await page.locator('tbody tr').count(),1); assert.equal(await page.locator('tbody tr .entry-name').innerText(),'new.txt');
    assert.equal(await page.getByText('加载更多失败，请重试。',{exact:true}).count(),0);
  });
  for (const action of ['delete','move']) await run(`batch-confirm-${action}`, async()=>{
    list=()=>({items:[node('one'),node('two'),node('three')],total:3}); await page.goto(origin);
    await page.getByLabel('选择 one.txt',{exact:true}).check(); await page.getByLabel('选择 two.txt',{exact:true}).check();
    await page.locator('.selection-bar').getByRole('button',{name:action==='delete'?'删除':'移动',exact:true}).click(); await topDialog();
    assert.deepEqual(await page.locator('.selection-chip').allTextContents(),['one.txt','two.txt']);
    await button('取消').click();
    await page.getByLabel('选择 two.txt',{exact:true}).uncheck(); await page.getByLabel('选择 three.txt',{exact:true}).check();
    await page.locator('.selection-bar').getByRole('button',{name:action==='delete'?'删除':'移动',exact:true}).click();
    assert.deepEqual(await page.locator('.selection-chip').allTextContents(),['one.txt','three.txt']);
    await topDialog(); await shot(`batch-confirm-${action}-targets`);
    await button(action==='delete'?'确认删除':'确认移动').dblclick(); await wait(150);
    const req=mutations.filter(r=>r.path.includes('/batch/')); assert.equal(req.length,1); assert.deepEqual(req[0].body.ids,['one','three']);
  });
  await run('return-current-folder',async()=>{
    list=folderList; await page.goto(origin); await button('A').waitFor(); assert.equal(await page.locator('.breadcrumb').getByRole('button').first().isDisabled(),true); await button('A').click(); await visible('report.txt'); assert.equal(await page.locator('.breadcrumb').getByRole('button',{name:'A',exact:true}).isDisabled(),true); await page.locator('.breadcrumb').getByRole('button').first().click(); await button('B').waitFor();
  });
  await run('append-keeps-visible-selection',async()=>{
    list=p=>({items:[node(p.get('page')==='2'?'second':'first')],total:100}); await page.goto(origin); await page.getByText('分页',{exact:true}).click(); await visible('first.txt'); await page.getByLabel('选择 first.txt',{exact:true}).check(); await button('加载更多').click(); await visible('second.txt'); assert.equal(await page.getByLabel('选择 first.txt',{exact:true}).isChecked(),true); await page.locator('.selection-bar').getByRole('button',{name:'删除',exact:true}).click(); assert.deepEqual(await page.locator('.selection-chip').allTextContents(),['first.txt']); await button('确认删除').click(); await wait(100); assert.deepEqual(mutations.at(-1).body.ids,['first']);
  });
  for (const fail of [false,true]) await run(`share-return-${fail?'failure':'success'}`,async()=>{
    list=()=>({items:[node('target')],total:1}); await page.goto(origin+'/admin'); await page.getByRole('button',{name:'返回我的文件',exact:true}).click(); await row('target.txt').getByRole('button',{name:'分享',exact:true}).click(); holdMutation=true;
    await button('生成链接').dblclick(); await wait(100); assert.equal(mutations.length,1); await page.goBack(); await page.goForward(); await row('target.txt').getByRole('button',{name:'分享',exact:true}).click(); await page.locator('#shareExpirySelect').selectOption('custom'); await release(fail); assert.equal(await page.locator('#shareExpirySelect').inputValue(),'custom'); assert.equal(await page.locator('.credential-row').count(),0); assert.equal(await page.getByText('synthetic failure',{exact:true}).count(),0);
  });
  await run('share-failure-retry',async()=>{
    list=()=>({items:[node('target')],total:1}); await page.goto(origin); await row('target.txt').getByRole('button',{name:'分享',exact:true}).click(); holdMutation=true; await button('生成链接').dblclick(); await wait(80); await release(true); await visible('synthetic failure'); assert.equal(mutations.length,1); holdMutation=false; await button('生成链接').click(); await visible('永久有效'); assert.equal(mutations.length,2);
  });
  for (const type of ['file','folder']) for (const [timezoneId, suffix, expectedExpiry] of [
    ['UTC', 'utc', '2099-01-02T03:04:00.000Z'],
    ['Asia/Shanghai', 'shanghai', '2099-01-01T19:04:00.000Z'],
  ]) await run(`share-validation-${type}-${suffix}`, async()=>{
    list=()=>({items:[node('target','target',type)],total:1}); await page.goto(origin); await row('target').getByRole('button',{name:'分享',exact:true}).click(); await page.locator('#shareExpirySelect').selectOption('custom');
    for (const value of ['', '2020-01-01T12:00', '']) { await page.locator('#shareExpiryCustomInput').fill(value); await button('生成链接').click(); await visible('请选择有效且晚于当前时间'); assert.equal(mutations.length,0); }
    await page.locator('#shareExpiryCustomInput').fill('2099-01-02T03:04'); await page.locator('#shareExpiryCustomInput').fill(''); await button('生成链接').click(); assert.equal(mutations.length,0);
    await page.locator('#shareExpiryCustomInput').pressSequentially('invalid'); await button('生成链接').click(); assert.equal(mutations.length,0);
    await page.locator('#shareExpiryCustomInput').fill('2099-01-02T03:04'); await button('生成链接').dblclick(); await visible('2099'); assert.equal(mutations.length,1); assert.equal(mutations[0].body.expiresAt,expectedExpiry);
    await button('关闭').last().click(); await row('target').getByRole('button',{name:'已分享',exact:true}).click(); await visible('2099'); await button('取消分享').click(); await wait(80);
    await row('target').getByRole('button',{name:'分享',exact:true}).click(); await button('生成链接').click(); await visible('永久有效'); assert.deepEqual(mutations.at(-1).body,{});
  }, timezoneId);
  for (const mode of ['loading','failure','stale']) await run(`gc-usage-${mode}`,async()=>{
    // 用量未知时两个执行入口都必须保持禁用；旧空闲快照不能覆盖新执行态。
    holdUsage=true;
    await page.goto(origin+'/admin'); await button('查询候选').click(); await button('执行深度回收').waitFor();
    assert.equal(await button('手动回收空间').isDisabled(),true);
    assert.equal(await button('执行深度回收').isDisabled(),true);
    if(mode==='failure') {
      await release(true); await visible('扫描失败，请检查网络后重试');
      assert.equal(await button('手动回收空间').isDisabled(),true);
      assert.equal(await button('执行深度回收').isDisabled(),true);
      holdUsage=false; await button('重试').click();
      await page.locator('.zone-usage-device-name').waitFor();
      assert.equal(await button('手动回收空间').isEnabled(),true);
      assert.equal(await button('执行深度回收').isEnabled(),true);
    } else if(mode==='stale') {
      holdUsage=false; running=true; await button('刷新').click(); await button('已有 GC 在执行中').first().waitFor();
      await release();
      assert.equal(await button('已有 GC 在执行中').count(),2);
      for (const entry of await button('已有 GC 在执行中').all()) assert.equal(await entry.isDisabled(),true);
    }
    assert.equal(requests.filter(r=>/\/gc\/(run|deep\/run)$/.test(r.path)).length,0);
  });
  for (const deep of [false,true]) await run(`gc-${deep?'deep':'shallow'}-usage-failure`,async()=>{
    await page.goto(origin+'/admin');
    await page.locator('.zone-usage-device-name').waitFor();
    if(deep) { await button('查询候选').click(); await button('执行深度回收').waitFor(); }
    failUsage=true;
    await button(deep?'执行深度回收':'手动回收空间').click();
    await visible('连接中断，无法确认执行结果'); await visible('扫描失败，请检查网络后重试');
    assert.equal(await button('手动回收空间').isDisabled(),true);
    if(deep) assert.equal(await button('执行深度回收').isDisabled(),true);
    await page.locator('.alert.warning').scrollIntoViewIfNeeded(); await shot(`gc-${deep?'deep':'shallow'}-usage-failure-blocked`);
    failUsage=false; await button('重试').click(); await button('已有 GC 在执行中').first().waitFor();
    assert.equal(await button('已有 GC 在执行中').first().isDisabled(),true);
    assert.equal(requests.filter(r=>/\/gc\/(run|deep\/run)$/.test(r.path)).length,1);
  });
  for (const deep of [false,true]) for (const mode of ['eof','disconnect','success','failure']) await run(`gc-${deep?'deep':'shallow'}-${mode}`,async()=>{
    gcMode=mode; await page.goto(origin+'/admin');
    if (deep) { await button('查询候选').click(); await button('执行深度回收').dblclick(); } else await button('手动回收空间').dblclick();
    if (['eof','disconnect'].includes(mode)) { await visible('连接中断，无法确认执行结果'); assert.equal(await button('已有 GC 在执行中').first().isDisabled(),true); }
    else if(mode==='failure') await page.locator('.alert.danger').filter({hasText:deep?'深度回收失败':'回收失败'}).waitFor(); else await page.locator('.alert.success').filter({hasText:deep?'全部成功回收':'释放'}).waitFor();
    if (['eof','disconnect'].includes(mode)) { running=false; await button('刷新').click(); await button('手动回收空间').waitFor(); assert.equal(await button('手动回收空间').isEnabled(),true); await visible('连接中断，无法确认执行结果'); }
    assert.equal(requests.filter(r=>/\/gc\/(run|deep\/run)$/.test(r.path)).length,1);
  });
}
await writeFile(`${out}/requests-and-results.json`,JSON.stringify({scope:'真实 Chromium + 本机合成 HTTP API；不代表真实后端或设备验证',baseline,results},null,2));
await browser.close(); await new Promise(resolve=>server.close(resolve));
if ((baseline || uploadNegative) ? results.some(r=>r.passed) : results.some(r=>!r.passed)) process.exitCode=1;
