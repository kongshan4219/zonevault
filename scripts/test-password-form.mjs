// 验证真实构建产物的两个改密入口；仅 API fetch 被模拟，不接触任何后端账号。
// 先 make build。PLAYWRIGHT_MODULE 可指向环境已有的 playwright 模块；不添加项目依赖。
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { resolve, extname } from 'node:path';
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');
const root = resolve(process.argv[2] || 'internal/webui/dist');
const evidence = process.argv[3] ? resolve(process.argv[3]) : null;
if (evidence) await mkdir(evidence, { recursive: true });
const server = createServer(async (req, res) => {
  const path = resolve(root, '.' + new URL(req.url, 'http://localhost').pathname);
  if (!path.startsWith(root + '/') && path !== root) { res.writeHead(403).end(); return; }
  try {
    const file = extname(path) ? path : resolve(root, 'index.html');
    res.setHeader('Content-Type', ({'.js':'application/javascript','.css':'text/css','.html':'text/html','.svg':'image/svg+xml'})[extname(file)] || 'application/octet-stream');
    res.end(await readFile(file));
  } catch { res.writeHead(404).end(); }
});
await new Promise(done => server.listen(0, '127.0.0.1', done));
let browser;
let failures = 0;
try {
  browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH || '/usr/bin/chromium', headless: true, args: ['--no-sandbox'] });
  for (const forced of [false, true]) {
    for (const [kind, current] of [
      ['normal','ordinary-password'],
      ['spaces','        '],
      ['unicode-spaces','\u3000'.repeat(8)],
      ['padded',' padded-password '],
      ['empty',''],
    ]) {
      const page = await browser.newPage({ viewport: {width: 1280, height: 960} });
      const calls = [];
      const pageErrors = [];
      page.on('pageerror', error => pageErrors.push(error.message));
      try {
        await page.route('**/api/v1/**', async route => {
          const url = new URL(route.request().url());
          let body = {};
          if (url.pathname === '/api/v1/auth/session') body = { username:'synthetic',isAdmin:false,isSuperAdmin:false,mustChangePassword:forced };
          else if (url.pathname === '/api/v1/auth/change-password') calls.push(route.request().postDataJSON());
          else if (url.pathname === '/api/v1/files/stats') body = {usedBytes:0};
          else if (url.pathname === '/api/v1/messages') body = {items:[],unreadCount:0};
          else if (url.pathname === '/api/v1/files') body = {folder:null,breadcrumbs:[],items:[],total:0};
          else if (url.pathname === '/api/v1/s3/buckets') body = {items:[]};
          await route.fulfill({status:200,contentType:'application/json',body:JSON.stringify(body)});
        });
        await page.goto(`http://127.0.0.1:${server.address().port}/`);
        if (!forced) {
          await page.locator('.user-trigger').click();
          await page.getByRole('menuitem',{name:'修改密码',exact:true}).click();
        }
        await page.getByLabel('当前密码',{exact:true}).fill(current);
        await page.getByLabel('新密码',{exact:true}).fill(' new-password ');
        await page.getByLabel('确认新密码',{exact:true}).fill(' new-password ');
        const submit = page.getByRole('button',{name:'确认修改',exact:true});
        if (!forced) {
          assert(await submit.evaluate(el => {const r=el.getBoundingClientRect();return document.elementFromPoint(r.x+r.width/2,r.y+r.height/2)===el;}), 'dialog submit is not topmost');
        }
        if (evidence && (kind === 'spaces' || kind === 'unicode-spaces')) await page.screenshot({path:resolve(evidence, `${forced?'forced':'dialog'}-${kind}.png`)});
        assert.equal(await submit.isEnabled(), current !== '', 'password byte semantics disagree with button state');
        if (current !== '') {
          await submit.click();
          await page.waitForFunction(() => !document.querySelector('#changePwCurrent, #fcpCurrentPassword'));
          assert.deepEqual(calls, [{currentPassword:current,newPassword:' new-password '}]);
        } else assert.equal(calls.length,0);
        assert.deepEqual(pageErrors, [], 'page raised an uncaught error');
        console.log(`PASS ${forced?'forced':'dialog'} ${kind}`);
      } catch (error) {
        failures++;
        console.error(`FAIL ${forced?'forced':'dialog'} ${kind}: ${error.message}`);
      } finally { await page.close(); }
    }
  }
} finally {
  await browser?.close();
  await new Promise(done => server.close(done));
}
if (failures) process.exitCode=1;
