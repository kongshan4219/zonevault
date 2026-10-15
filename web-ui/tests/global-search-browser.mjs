import assert from 'node:assert/strict';
import http from 'node:http';
import { readFile, mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';
// 使用验证环境已有的驱动，只允许访问本测试进程创建的合成 HTTP 服务。
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');
const dist = path.resolve(process.env.ZV_DIST || 'internal/webui/dist');
const out = path.resolve('build/global-search-evidence');
await mkdir(out, { recursive: true });
const folders = [
  { id: 'a', name: '项目文档', parentId: null }, { id: 'b', name: '2026-Q3', parentId: 'a' },
  { id: 'c', name: '存储设计', parentId: 'b' }, { id: 'd', name: '图稿', parentId: 'c' },
  { id: 'archive', name: '归档', parentId: null },
];
const crumbs = id => { const result=[]; while(id) { const f=folders.find(x=>x.id===id); if(!f) break; result.unshift(f); id=f.parentId; } return result; };
const entries = [
  {id:'c',name:'架构方案',type:'folder',parentId:'b',path:'/项目文档/2026-Q3'},
  {id:'d',name:'架构资料',type:'folder',parentId:'c',path:'/项目文档/2026-Q3/存储设计'},
  ...Array.from({length:125},(_,i)=>({id:`f${i}`,name:`架构图-${String(i).padStart(3,'0')}.png`,type:'file',parentId:'d',path:'/项目文档/2026-Q3/存储设计/图稿'})),
];
const json=(res,data,status=200)=>{ res.writeHead(status,{'Content-Type':'application/json'}); res.end(JSON.stringify(data)); };
const failure=(code='MOCK_ERROR')=>({error:{code,message:'synthetic failure'}});
const listNode = n => ({...n,type:n.type??'folder',sizeBytes:100,modifiedAt:'2026-01-01T00:00:00Z',share:null});
let requests=[], holds=[], hold=()=>false, search, locate, directory;
function defaults() {
 search = p => {
  const q=(p.get('q')??'').trim().toLowerCase(), size=Number(p.get('pageSize')||8), page=Number(p.get('page')||1);
  const found=q?entries.filter(x=>x.name.toLowerCase().includes(q)):[];
  return {items:found.slice((page-1)*size,page*size),total:found.length};
 };
 locate=id=>{const target=entries.find(x=>x.id===id),chain=crumbs(target.type==='folder'?target.id:target.parentId);return {target,folder:chain.at(-1)??null,breadcrumbs:chain};};
 directory=p=>{ const id=p.get('parentId'); const chain=crumbs(id); const children=folders.filter(f=>f.parentId===id).map(listNode); if(id==='d')children.push(listNode(entries[2])); return {folder:chain.at(-1)??null,breadcrumbs:chain,items:children,total:children.length}; };
}
const server=http.createServer(async(req,res)=>{
 const u=new URL(req.url,'http://localhost');
 if(!u.pathname.startsWith('/api/')){try{const name=u.pathname.startsWith('/assets/')?u.pathname.slice(1):'index.html';res.setHeader('Content-Type',name.endsWith('.js')?'text/javascript':name.endsWith('.css')?'text/css':'text/html');res.end(await readFile(path.join(dist,name)));}catch{res.writeHead(404);res.end();}return;}
 let body='';for await(const chunk of req)body+=chunk;
 const record={method:req.method,path:u.pathname,query:Object.fromEntries(u.searchParams),body:body?JSON.parse(body):null};requests.push(record);
 let data;
 if(u.pathname==='/api/v1/auth/session')data={username:'synthetic-reviewer',isAdmin:true,isSuperAdmin:true,mustChangePassword:false};
 else if(u.pathname==='/api/v1/auth/logout')data=failure();
 else if(u.pathname==='/api/v1/files/upload/commit')data={name:record.body.name,parentId:record.body.parentId,sizeBytes:4};
 else if(u.pathname==='/api/v1/files/search')data=search(u.searchParams);
 else if(u.pathname.endsWith('/location'))data=locate(u.pathname.split('/').at(-2));
 else if(u.pathname==='/api/v1/files')data=directory(u.searchParams);
 else if(u.pathname==='/api/v1/files/stats')data={usedBytes:200};
 else data={items:[],total:0,unreadCount:0};
 if(hold(record)){holds.push({res,data,record});return;}
 json(res,data,data?.error?data.error.code==='NOT_FOUND'?404:500:200);
});
await new Promise(resolve=>server.listen(0,'127.0.0.1',resolve));
const origin=`http://127.0.0.1:${server.address().port}`;
if (process.env.ZV_SEARCH_PREVIEW === '1') {
 defaults();console.log(`Search built preview (synthetic API): ${origin}/?view=search&q=${encodeURIComponent('架构')}&page=1&pageSize=50`);
 await new Promise(resolve=>{process.once('SIGTERM',resolve);process.once('SIGINT',resolve);});
 server.closeAllConnections();await new Promise(resolve=>server.close(resolve));process.exit(0);
}
const browser=await chromium.launch({executablePath:process.env.CHROMIUM||'/usr/bin/chromium',headless:true,args:['--no-sandbox']});
let page;const results=[];
const delay=ms=>new Promise(r=>setTimeout(r,ms));
const btn=name=>page.getByRole('button',{name,exact:true});
const input=()=>page.getByRole('textbox',{name:'搜索全部文件',exact:true});
const searchRows=()=>page.locator('.search-table tbody tr');
const ready=async()=>{await page.waitForFunction(()=>{
  const p=new URL(location.href).searchParams;const current=Number(p.get('page')||1),size=Number(p.get('pageSize')||50);
  return document.querySelector('.search-heading h1')?.textContent.includes(`“${p.get('q')}”`) && !!document.querySelector('.search-table tbody tr') && document.querySelector('.search-pager')?.textContent.includes(`第 ${(current-1)*size+1}–`);
});};
const until=async(fn)=>{for(let i=0;i<100;i++){if(fn())return;await delay(20);}assert.fail('condition timed out');};
const release=async(fail=false)=>{const pending=holds.splice(0);for(const h of pending)json(h.res,fail?failure():h.data,fail?500:200);await delay(150);};
const url=(q='架构',p=1,size=50)=>`${origin}/?${new URLSearchParams({view:'search',q,page:p,pageSize:size})}`;
async function run(name,fn){
 defaults();requests=[];holds=[];hold=()=>false;
 const context=await browser.newContext({viewport:{width:1440,height:1000},serviceWorkers:'block'});
 await context.route('**/*',r=>new URL(r.request().url()).origin===origin?r.continue():r.abort());
 page=await context.newPage();page.setDefaultTimeout(5000);const errors=[];page.on('pageerror',e=>errors.push(e.message));let error;
 try{await fn();assert.deepEqual(errors,[]);}catch(e){error=e.stack;}
 await page.screenshot({path:`${out}/${name}.png`,fullPage:true}).catch(()=>{});
 results.push({name,passed:!error,error,requests:[...requests],errors});console.log(`${error?'FAIL':'PASS'} ${name}${error?': '+error.split('\n')[0]:''}`);
 holds.forEach(h=>h.res.destroy());await context.close();
}
await run('quick-entry-and-focus',async()=>{
 await page.goto(origin);await input().click();await input().fill('架构');await btn('查看全部 127 项结果').waitFor();
 assert.equal(await page.locator('.global-search-result').count(),8);
 assert.equal(await page.locator('.global-search-panel').evaluate(el=>{const r=el.getBoundingClientRect();return el.contains(document.elementFromPoint(r.x+r.width/2,r.y+30));}),true);
 await page.screenshot({path:`${out}/quick-panel.png`,fullPage:true});
 await btn('查看全部 127 项结果').click();await ready();assert.equal(await searchRows().count(),50);
 assert.equal(await btn('上传').isDisabled(),true);assert.equal(await btn('新建文件夹').count(),0);assert.equal(await page.getByLabel('搜索当前文件夹',{exact:true}).count(),0);
 await input().click();await input().fill('不存在');await page.getByText('查看全部 0 项结果',{exact:true}).waitFor();assert.equal(await searchRows().count(),50);
 await input().press('Escape');assert.equal(await page.locator('.global-search-panel').count(),0);
 await input().click();await btn('清除全局搜索输入').click();assert.equal(await searchRows().count(),50);
 await input().fill('架构图-001');await input().press('Enter');await ready();assert.equal(await searchRows().count(),1);
});
await run('pagination-127-complete',async()=>{
 await page.goto(url());const ids=[];
 for(let n=1;n<=3;n++){await ready();assert.equal(await searchRows().count(),n===3?27:50);ids.push(...await searchRows().evaluateAll(rows=>rows.map(x=>x.dataset.id)));if(n<3)await btn('下一页').click();}
 assert.equal(new Set(ids).size,127);assert.deepEqual(ids,entries.map(x=>x.id));await page.getByLabel('搜索每页条数').selectOption('10');await ready();assert.equal(await searchRows().count(),10);assert.equal(new URL(page.url()).searchParams.get('page'),'1');
});
await run('path-return-history-refresh',async()=>{
 await page.goto(url('架构',2,50));await ready();await page.locator('.search-table-wrap').evaluate(el=>{el.scrollTop=350;el.dispatchEvent(new Event('scroll'));});
 await searchRows().first().getByRole('button',{name:/架构图/}).click();await btn('← 返回搜索结果').waitFor();await page.locator('.breadcrumb').getByRole('button',{name:'图稿',exact:true}).waitFor();
 assert.deepEqual(await page.locator('.breadcrumb button').allTextContents(),['全部文件','项目文档','2026-Q3','存储设计','图稿']);
 await page.reload();await btn('← 返回搜索结果').waitFor();await page.locator('.breadcrumb').getByRole('button',{name:'2026-Q3',exact:true}).click();await btn('存储设计').waitFor();
 await btn('← 返回搜索结果').click();await ready();assert.equal(new URL(page.url()).searchParams.get('page'),'2');assert.equal(await page.locator('.search-table-wrap').evaluate(el=>el.scrollTop),350);
 const before=requests.filter(r=>r.path.endsWith('/search')).length;
 await searchRows().first().getByRole('button',{name:/架构图/}).click();await btn('← 返回搜索结果').waitFor();await page.goBack();await ready();assert.ok(requests.filter(r=>r.path.endsWith('/search')).length>before);assert.equal(await page.locator('.search-table-wrap').evaluate(el=>el.scrollTop),350);
});
await run('folder-target-and-ancestors',async()=>{
 await page.goto(url());await ready();await btn('架构资料').click();await page.locator('.breadcrumb').getByRole('button',{name:'图稿',exact:true}).waitFor();
 for(const name of ['存储设计','2026-Q3','项目文档','全部文件']){await page.locator('.breadcrumb').getByRole('button',{name,exact:true}).click();await page.locator('.content .entry-name').first().waitFor();}
 await btn('← 返回搜索结果').click();await ready();await page.setViewportSize({width:720,height:900});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);
});
await run('exit-restores-directory-preferences',async()=>{
 directory=p=>{const folder=folders[0];return {folder:p.has('parentId')?folder:null,breadcrumbs:p.has('parentId')?[folder]:[],items:p.has('parentId')?[listNode({id:'local',name:'local.txt',type:'file'})]:[listNode(folder)],total:p.has('parentId')?120:1};};
 await page.goto(origin);await btn('项目文档').click();await page.locator('.entry-name',{hasText:'local.txt'}).waitFor();await page.getByLabel('搜索当前文件夹',{exact:true}).fill('local');await delay(400);await page.getByLabel('排序方式').selectOption('size-desc');await page.getByLabel('每页条数').selectOption('10');await btn('下一页').click();await page.getByText('第 2 / 12 页 · 共 120 项',{exact:true}).waitFor();
 await page.getByTitle('网格视图').click();await input().click();await input().fill('架构');await input().press('Enter');await ready();await btn('退出搜索').click();await page.getByText('第 2 / 12 页 · 共 120 项',{exact:true}).waitFor();
 assert.equal(await page.getByLabel('搜索当前文件夹',{exact:true}).inputValue(),'local');assert.equal(await page.getByLabel('排序方式').inputValue(),'size-desc');assert.equal(await page.getByTitle('网格视图').getAttribute('aria-pressed'),'true');assert.equal(await btn('上传').isDisabled(),false);
});
await run('empty-query-no-request-and-no-results',async()=>{
 await page.goto(url(''));await page.getByText('输入名称，开始搜索',{exact:true}).waitFor();assert.equal(requests.filter(r=>r.path.endsWith('/search')).length,0);
 await input().click();await input().fill('无匹配');await input().press('Enter');await page.getByRole('heading',{name:'没有找到匹配的内容',exact:true}).waitFor();await page.locator('.search-heading-actions').getByRole('button',{name:'清空搜索'}).click();await page.getByText('输入名称，开始搜索',{exact:true}).waitFor();
});
await run('search-error-retry-and-loading',async()=>{
 hold=r=>r.path.endsWith('/search');await page.goto(url());await page.getByText('正在搜索…',{exact:true}).waitFor();assert.equal(await searchRows().count(),0);await until(()=>holds.length===1);await release(true);await page.getByText('搜索暂时失败',{exact:true}).waitFor();hold=()=>false;await btn('重试搜索').click();await ready();
});
await run('target-moved',async()=>{
 locate=id=>({target:{...entries.find(x=>x.id===id),name:'新的架构图.png',parentId:'archive',path:'/归档'},folder:folders[4],breadcrumbs:[folders[4]]});
 await page.goto(url());await ready();await btn('架构图-000.png').click();await page.getByText('目标的位置或名称已变化，已打开当前位置。',{exact:true}).waitFor();await page.locator('.breadcrumb').getByRole('button',{name:'归档',exact:true}).waitFor();
});
for(const missing of [true,false])await run(`location-${missing?'missing':'error-retry'}`,async()=>{
 const normal=locate;locate=()=>failure(missing?'NOT_FOUND':'MOCK_ERROR');await page.goto(url());await ready();await btn('架构图-000.png').click();await page.getByText(missing?'目标已删除或当前不可访问。':'暂时无法确认目标位置，请重试。',{exact:true}).waitFor();assert.equal(new URL(page.url()).searchParams.get('view'),'search');
 if(missing){await btn('刷新搜索结果').click();await ready();}else{locate=normal;await btn('重试打开位置').click();await btn('← 返回搜索结果').waitFor();}
});
await run('destination-disappears-after-location',async()=>{
 directory=p=>p.get('parentId')?failure('NOT_FOUND'):{folder:null,breadcrumbs:[],items:[],total:0};await page.goto(url());await ready();await btn('架构图-000.png').click();await page.getByText('文件列表加载失败，请检查网络后重试。',{exact:true}).waitFor();assert.equal(new URL(page.url()).searchParams.get('folder'),'d');await btn('← 返回搜索结果').click();await ready();
});
for(const fail of [false,true])await run(`quick-debounce-stale-${fail?'failure':'success'}`,async()=>{
 hold=r=>r.path.endsWith('/search')&&r.query.q==='架构';await page.goto(origin);await input().click();await input().fill('架构');await until(()=>holds.length===1);await input().fill('架构图-001');await release(fail);
 assert.equal(await page.locator('.global-search-result').count(),0);await btn('查看全部 1 项结果').waitFor();assert.equal(await page.locator('.global-search-result').count(),1);assert.equal(await page.locator('.global-search-error').count(),0);
});
for(const action of ['clear','escape','outside','submit','unmount'])await run(`quick-late-${action}`,async()=>{
 hold=r=>r.path.endsWith('/search')&&r.query.pageSize==='8';await page.goto(origin);await input().click();await input().fill('架构');await until(()=>holds.length===1);
 if(action==='clear')await btn('清除全局搜索输入').click();
 if(action==='escape')await input().press('Escape');
 if(action==='outside')await page.locator('.breadcrumb').click();
 if(action==='submit')await input().press('Enter');
 if(action==='unmount')await btn('回收站').click();
 await release();assert.equal(await page.locator('.global-search-panel').count(),0);if(action==='submit')await ready();
});
for(const fail of [false,true])await run(`results-stale-${fail?'failure':'success'}`,async()=>{
 hold=r=>r.path.endsWith('/search')&&r.query.page==='2';await page.goto(url());await ready();await btn('下一页').click();await until(()=>holds.length===1);await page.getByLabel('搜索每页条数').selectOption('10');await ready();await release(fail);assert.equal(await searchRows().count(),10);assert.equal(new URL(page.url()).searchParams.get('page'),'1');assert.equal(await page.getByText('搜索暂时失败',{exact:true}).count(),0);
});
for(const fail of [false,true])for(const action of ['page','draft','directory'])await run(`location-late-${action}-${fail?'failure':'success'}`,async()=>{
 hold=r=>r.path.endsWith('/location');await page.goto(url());await ready();await btn('架构图-000.png').click();await until(()=>holds.length===1);
 if(action==='page'){await btn('下一页').click();await ready();}if(action==='draft'){await input().click();await input().fill('新查询');}if(action==='directory'){await page.locator('.side-nav').getByRole('button',{name:'全部文件',exact:true}).click();await btn('项目文档').click();await btn('2026-Q3').waitFor();}
 const before=page.url();await release(fail);assert.equal(page.url(),before);assert.equal(await page.getByText("暂时无法确认目标位置，请重试。",{exact:true}).count(),0);assert.equal(await page.getByText('正在确认目标位置…',{exact:true}).count(),0);
});
await run('page-shrink-corrects-last-page',async()=>{
 search=p=>({items:p.get('page')==='1'?entries.slice(0,12):[],total:12});await page.goto(url('架构',3));await ready();assert.equal(new URL(page.url()).searchParams.get('page'),'1');assert.equal(await searchRows().count(),12);await page.getByText('结果数量已变化，已返回最后一个有效页。',{exact:true}).waitFor();assert.equal(requests.filter(r=>r.path.endsWith('/search')).length,2);
});
await run('quick-error-retry-and-composition',async()=>{
 const normal=search; search=()=>failure();await page.goto(origin);await input().click();await input().fill('架构');await btn('重试快速搜索').waitFor();search=normal;await btn('重试快速搜索').click();await btn('查看全部 127 项结果').waitFor();
 await input().click();await input().dispatchEvent('keydown',{key:'Enter',code:'Enter',isComposing:true});await delay(100);assert.equal(new URL(page.url()).searchParams.get('view'),null);
 await input().press('Enter');await ready();
});
await run('directory-path-authoritative-after-location',async()=>{
 const normal=directory;directory=p=>p.get('parentId')==='d'?{folder:folders[3],breadcrumbs:[folders[4],{...folders[3],parentId:'archive'}],items:[listNode(entries[2])],total:1}:normal(p);
 await page.goto(url());await ready();await btn('架构图-000.png').click();await page.locator('.breadcrumb').getByRole('button',{name:'归档',exact:true}).waitFor();assert.deepEqual(await page.locator('.breadcrumb button').allTextContents(),['全部文件','归档','图稿']);
 await page.setViewportSize({width:720,height:900});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);
});
for(const fail of [false,true])await run(`query-stale-${fail?'failure':'success'}`,async()=>{
 hold=r=>r.path.endsWith('/search')&&r.query.q==='架构';await page.goto(url());await until(()=>holds.length===1);await input().click();await input().fill('架构图-001');await input().press('Enter');await ready();await release(fail);assert.equal(await searchRows().count(),1);assert.equal(await page.getByText('搜索暂时失败',{exact:true}).count(),0);
});
await run('infinite-origin-restores-batches',async()=>{
 directory=p=>({folder:null,breadcrumbs:[],items:[listNode({id:p.get('page')==='2'?'second':'first',name:p.get('page')==='2'?'second.txt':'first.txt',type:'file'})],total:100});
 await page.goto(origin);await page.getByText('first.txt',{exact:true}).waitFor();await page.getByText('分页',{exact:true}).click();await page.getByText('first.txt',{exact:true}).waitFor();await btn('加载更多').click();await page.getByText('second.txt',{exact:true}).waitFor();
 await input().click();await input().fill('架构');await input().press('Enter');await ready();await btn('退出搜索').click();await page.getByText('second.txt',{exact:true}).waitFor();assert.equal(await page.locator('tbody .entry-name').count(),2);assert.equal(await page.locator('.switch-input').isChecked(),false);
});
await run('continuous-shrink-stops-and-retries',async()=>{
 search=p=>({items:[],total:p.get('page')==='9'?120:60});await page.goto(url('架构',9));await page.getByText('搜索暂时失败',{exact:true}).waitFor();assert.equal(requests.filter(r=>r.path.endsWith('/search')).length,2);
 defaults();await btn('重试搜索').click();await ready();
});
await run('latest-location-wins',async()=>{
 const normal=locate;locate=id=>id==='f1'?{target:{...entries[3],parentId:'archive',path:'/归档'},folder:folders[4],breadcrumbs:[folders[4]]}:normal(id);
 hold=r=>r.path==='/api/v1/files/f0/location';await page.goto(url());await ready();await btn('架构图-000.png').click();await until(()=>holds.length===1);await btn('架构图-001.png').click();await page.locator('.breadcrumb').getByRole('button',{name:'归档',exact:true}).waitFor();await release();assert.equal(new URL(page.url()).searchParams.get('folder'),'archive');
});
await run('upload-refresh-does-not-leave-results',async()=>{
 const normal=directory;directory=p=>!p.has('page')?{folder:null,breadcrumbs:[],items:[listNode({id:'uploaded',name:'upload.txt',type:'file'})],total:1}:normal(p);hold=r=>r.path==='/api/v1/files'&&!r.query.page;
 await page.goto(origin);await btn('项目文档').waitFor();await page.locator('input[type=file]:not([webkitdirectory])').setInputFiles({name:'upload.txt',mimeType:'text/plain',buffer:Buffer.from('mock')});await until(()=>holds.length===1);
 await input().click();await input().fill('架构');await input().press('Enter');await ready();const before=requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length;await release();assert.equal(await searchRows().count(),50);assert.equal(requests.filter(r=>r.path==='/api/v1/files'&&r.query.page).length,before);
});
await run('search-logout-clears-view',async()=>{
 await page.goto(url());await ready();await page.locator('.user-trigger').click();await page.getByRole('menuitem',{name:'登出',exact:true}).click();await page.getByRole('heading',{name:'登录',exact:true}).waitFor();assert.equal(await searchRows().count(),0);
});
await browser.close();await new Promise(resolve=>server.close(resolve));await writeFile(`${out}/results.json`,JSON.stringify(results,null,2));process.exitCode=results.some(r=>!r.passed)?1:0;
