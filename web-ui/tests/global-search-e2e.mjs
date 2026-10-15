import assert from 'node:assert/strict';
import { readFile, mkdir, writeFile } from 'node:fs/promises';
import path from 'node:path';

// 只能由隔离启动器传入本次 fixture；没有模拟 API 或替换 fetch。
const manifest = JSON.parse(await readFile(process.env.ZV_E2E_MANIFEST, 'utf8'));
const { origin, accounts: [a, b], binarySHA256 } = manifest;
assert.equal(new URL(origin).hostname, '127.0.0.1');
const out = path.resolve(process.env.ZV_E2E_OUT);
await mkdir(out, { recursive: true });
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright');
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM || '/usr/bin/chromium', headless: true, args: ['--no-sandbox'] });
const results = [];
const searchURL = (q = '架构', page = 1, pageSize = 50) => `${origin}/?${new URLSearchParams({ view: 'search', q, page, pageSize })}`;
const find = (account, name) => account.nodes.find(n => n.name === name);
const chain = (account, id) => {
  const nodes = [];
  while (id) { const node = account.nodes.find(n => n.id === id); assert.ok(node); nodes.unshift(node); id = node.parentId; }
  return nodes;
};
const button = (page, name) => page.getByRole('button', { name, exact: true });
const input = page => page.getByRole('textbox', { name: '搜索全部文件', exact: true });
const rows = page => page.locator('.search-table tbody tr');
const ids = page => rows(page).evaluateAll(elements => elements.map(el => el.dataset.id));

async function login(page, account) {
  await page.goto(origin);
  await page.getByLabel('用户名', { exact: true }).fill(account.username);
  await page.getByLabel('密码', { exact: true }).fill(account.password);
  await button(page, '登 录').click();
  await input(page).waitFor();
  await page.locator('.entry-name', { hasText: '项目文档' }).waitFor();
}

async function ready(page, total, q = '架构', pageNumber = 1, pageSize = 50) {
  await page.waitForFunction(({ total, q, pageNumber, pageSize }) => {
    const params = new URL(location.href).searchParams;
    const count = Math.min(pageSize, total - (pageNumber - 1) * pageSize);
    return params.get('q') === q && Number(params.get('page')) === pageNumber && Number(params.get('pageSize')) === pageSize
      && document.querySelector('.search-summary')?.textContent.includes(`共 ${total} 项`)
      && document.querySelector('.search-pager')?.textContent.includes(`第 ${(pageNumber - 1) * pageSize + 1}–`)
      && document.querySelectorAll('.search-table tbody tr').length === count;
  }, { total, q, pageNumber, pageSize });
}

async function directory(page, account, id) {
  const expected = ['全部文件', ...chain(account, id).map(n => n.name)];
  await page.waitForFunction(({ id, expected }) => new URL(location.href).searchParams.get('folder') === id
    && JSON.stringify([...document.querySelectorAll('.breadcrumb button')].map(el => el.textContent)) === JSON.stringify(expected)
    && [...document.querySelectorAll('.breadcrumb button')].at(-1)?.disabled === true
    && !document.querySelector('.table-loading') && !!document.querySelector('.content .panel-card, .content .drop-zone'), { id, expected });
}

// 权限探测也从已登录浏览器发出，使用真实会话 Cookie；只记录状态和无凭据的业务响应。
async function api(page, pathname, method = 'GET', body) {
  return page.evaluate(async ({ pathname, method, body }) => {
    const response = await fetch(pathname, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined });
    return { status: response.status, body: await response.json().catch(() => null) };
  }, { pathname, method, body });
}

async function run(name, account, test) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, timezoneId: 'Asia/Shanghai', serviceWorkers: 'block' });
  await context.route('**/*', route => new URL(route.request().url()).origin === origin ? route.continue() : route.abort());
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [], requests = [], responses = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('response', response => {
    const url = new URL(response.url());
    if (!url.pathname.startsWith('/api/')) return;
    const record = { method: response.request().method(), path: url.pathname, query: Object.fromEntries(url.searchParams), status: response.status() };
    requests.push(record);
    if (url.pathname === '/api/v1/files/search' || url.pathname.endsWith('/location') || url.pathname === '/api/v1/files') {
      responses.push(response.json().then(body => { record.body = body; }).catch(() => {}));
    }
  });
  let error;
  try {
    await login(page, account);
    await test(page, context);
    assert.deepEqual(errors, []);
  } catch (e) { error = e.stack; }
  await page.screenshot({ path: `${out}/${name}.png`, fullPage: true }).catch(() => {});
  await context.close();
  await Promise.allSettled(responses);
  results.push({ name, account: account.username, passed: !error, error, errors, requests });
  console.log(`${error ? 'FAIL' : 'PASS'} ${name}${error ? ': ' + error.split('\n')[0] : ''}`);
}

try {
  await run('quick-search-real-session-and-focus', a, async page => {
    await input(page).click();
    await input(page).fill('架构');
    await button(page, '查看全部 127 项结果').waitFor();
    assert.equal(await page.locator('.global-search-result').count(), 8);
    assert.equal(await page.locator('.global-search-panel').evaluate(el => {
      const r = el.getBoundingClientRect();
      return [30, r.height - 25].every(y => el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + y)));
    }), true);
    await page.screenshot({ path: `${out}/quick-panel.png`, fullPage: true });
    await input(page).press('Escape');
    assert.equal(await page.locator('.global-search-panel').count(), 0);
    await page.getByLabel('搜索当前文件夹', { exact: true }).click();
    await input(page).click();
    await button(page, '查看全部 127 项结果').waitFor();
    await page.getByLabel('搜索当前文件夹', { exact: true }).click();
    assert.equal(await page.locator('.global-search-panel').count(), 0);
    await input(page).click();
    await button(page, '查看全部 127 项结果').click();
    await ready(page, 127);
    assert.deepEqual(await ids(page), a.expected.slice(0, 50).map(n => n.id));
  });

  for (const account of [a, b]) await run(`pagination-${account.username}-complete`, account, async page => {
    const total = account.expected.length;
    await page.goto(searchURL());
    for (const size of [50, 10, 200]) {
      if (size !== 50) await page.getByLabel('搜索每页条数').selectOption(String(size));
      const seen = [];
      for (let p = 1; p <= Math.ceil(total / size); p++) {
        await ready(page, total, '架构', p, size);
        const expected = account.expected.slice((p - 1) * size, p * size);
        assert.deepEqual(await ids(page), expected.map(n => n.id));
        assert.deepEqual(await page.locator('.search-parent-path').allTextContents(), expected.map(n => n.path === '/' ? '全部文件' : `全部文件${n.path}`));
        seen.push(...await ids(page));
        if (size === 50) await page.screenshot({ path: `${out}/${account.username}-page-${p}.png`, fullPage: true });
        if (p < Math.ceil(total / size)) await button(page, '下一页').click();
      }
      assert.equal(new Set(seen).size, total);
      assert.deepEqual(seen, account.expected.map(n => n.id));
      assert.equal(seen.includes(account.trashed.id), false);
      assert.equal(await button(page, '下一页').isDisabled(), true);
    }
    await page.reload();
    await ready(page, total, '架构', 1, 200);
  });

  await run('deep-file-ancestors-return-and-history', a, async page => {
    const target = a.expected[50];
    await page.goto(searchURL('架构', 2));
    await ready(page, 127, '架构', 2);
    await page.locator(`tr[data-id="${target.id}"] .search-file-link`).click();
    await directory(page, a, target.parentId);
    await page.screenshot({ path: `${out}/complete-path.png`, fullPage: true });
    await page.reload();
    await directory(page, a, target.parentId);
    const ancestors = chain(a, target.parentId);
    for (let i = ancestors.length - 2; i >= 0; i--) {
      await page.locator('.breadcrumb button').nth(i + 1).click();
      await directory(page, a, ancestors[i].id);
    }
    await page.locator('.breadcrumb button').first().click();
    await directory(page, a, null);
    await button(page, '← 返回搜索结果').click();
    await ready(page, 127, '架构', 2);
    await page.locator(`tr[data-id="${target.id}"] .search-file-link`).click();
    await directory(page, a, target.parentId);
    await page.goBack();
    await ready(page, 127, '架构', 2);
    await page.goForward();
    await directory(page, a, target.parentId);
    await page.setViewportSize({ width: 720, height: 900 });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  });

  await run('folder-itself-and-root-file', a, async page => {
    await page.goto(searchURL()); await ready(page, 127);
    const folder = find(a, '架构方案');
    await page.locator(`tr[data-id="${folder.id}"] .search-file-link`).click();
    await directory(page, a, folder.id);
    await button(page, '← 返回搜索结果').click(); await ready(page, 127);
    await input(page).click(); await input(page).fill('根部说明'); await input(page).press('Enter');
    await ready(page, 1, '根部说明');
    await button(page, '根部说明.txt').click(); await directory(page, a, null);
    assert.equal(await page.locator('.preview-modal').count(), 0);
  });

  for (const [own, foreign] of [[a, b], [b, a]]) await run(`isolation-${own.username}`, own, async page => {
    const ownIDs = new Set(own.nodes.map(n => n.id));
    const response = await api(page, `/api/v1/files/search?q=${encodeURIComponent('架构')}&pageSize=200&ownerId=${foreign.id}`);
    assert.equal(response.status, 200);
    assert.equal(response.body.total, own.expected.length);
    assert.deepEqual(response.body.items.map(n => n.id), own.expected.map(n => n.id));
    assert.ok(response.body.items.every(n => ownIDs.has(n.id)));
    const target = foreign.expected.find(n => n.type === 'file');
    for (const pathname of [`/api/v1/files/${target.id}/location`, `/api/v1/files?parentId=${target.parentId}`, `/api/v1/files/${own.trashed.id}/location`, '/api/v1/files/not-a-uuid/location']) {
      const denied = await api(page, pathname);
      assert.equal(denied.status, 404);
      assert.equal(denied.body.error.code, 'NOT_FOUND');
      assert.equal(JSON.stringify(denied.body).includes(target.name), false);
    }
    await page.goto(searchURL(`${foreign.username}专属`));
    await page.getByRole('heading', { name: '没有找到匹配的内容', exact: true }).waitFor();
    await page.goto(`${origin}/?folder=${target.parentId}`);
    await page.getByText('文件列表加载失败，请检查网络后重试。', { exact: true }).waitFor();
    assert.equal(await page.locator('.entry-name').count(), 0);
    const ownFile = own.expected.find(n => n.type === 'file');
    const location = await api(page, `/api/v1/files/${ownFile.id}/location`);
    assert.equal(location.status, 200);
    assert.deepEqual(location.body.breadcrumbs.map(n => n.id), chain(own, ownFile.parentId).map(n => n.id));
    assert.ok(location.body.breadcrumbs.every(n => ownIDs.has(n.id)));
  });

  await run('logout-and-account-switch', a, async page => {
    await page.goto(searchURL('架构', 2)); await ready(page, 127, '架构', 2);
    await page.locator('.user-trigger').click();
    await page.getByRole('menuitem', { name: '登出', exact: true }).click();
    await page.getByRole('heading', { name: '登录', exact: true }).waitFor();
    assert.equal(await rows(page).count(), 0);
    for (const pathname of ['/api/v1/files/search?q=架构', `/api/v1/files/${a.expected[2].id}/location`]) {
      assert.equal((await api(page, pathname)).status, 401);
    }
    await login(page, b);
    await page.goto(searchURL()); await ready(page, 17);
    assert.deepEqual(await ids(page), b.expected.map(n => n.id));
    await page.reload(); await ready(page, 17);
  });

  await run('moved-target-resolves-current-path', a, async page => {
    const target = find(a, '位置变化说明.txt'), archive = find(a, '归档');
    await page.goto(searchURL('位置变化')); await ready(page, 1, '位置变化');
    try {
      const moved = await api(page, `/api/v1/files/${target.id}/move`, 'POST', { name: '位置变化新名称.txt', parentId: archive.id });
      assert.equal(moved.status, 200);
      await button(page, target.name).click(); await directory(page, a, archive.id);
      await page.getByText('目标的位置或名称已变化，已打开当前位置。', { exact: true }).waitFor();
      await page.getByRole('button', { name: '位置变化新名称.txt', exact: true }).waitFor();
    } finally {
      const restored = await api(page, `/api/v1/files/${target.id}/move`, 'POST', { name: target.name, parentId: target.parentId });
      assert.equal(restored.status, 200);
    }
  });

  await run('deleted-target-stays-in-search', a, async page => {
    const target = find(a, '删除变化说明.txt');
    await page.goto(searchURL('删除变化')); await ready(page, 1, '删除变化');
    assert.equal((await api(page, `/api/v1/files/${target.id}`, 'DELETE')).status, 204);
    await button(page, target.name).click();
    await page.getByText('目标已删除或当前不可访问。', { exact: true }).waitFor();
    assert.equal(new URL(page.url()).searchParams.get('view'), 'search');
    await button(page, '刷新搜索结果').click();
    await page.getByRole('heading', { name: '没有找到匹配的内容', exact: true }).waitFor();
  });

  // 迟到响应保持真实后端的状态码和响应体，只延后交付；不制造 API 数据。
  for (const kind of ['quick-query', 'results-page', 'location-directory']) await run(`late-real-response-${kind}`, a, async page => {
    let deliver, reached, completed;
    const arrived = new Promise(resolve => { reached = resolve; });
    const gate = new Promise(resolve => { deliver = resolve; });
    const delivered = new Promise(resolve => { completed = resolve; });
    const release = async () => {
      deliver(); await delivered;
      // 等真实响应交付后的渲染帧，再断言旧响应没有覆盖当前状态。
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    };
    const match = kind === 'location-directory' ? '**/api/v1/files/*/location' : '**/api/v1/files/search?*';
    let held = false;
    await page.route(match, async route => {
      const p = new URL(route.request().url()).searchParams;
      const shouldHold = !held && (kind === 'quick-query' ? p.get('q') === '架构' && p.get('pageSize') === '8' : kind === 'results-page' ? p.get('page') === '2' : true);
      if (!shouldHold) return route.continue();
      held = true;
      const response = await route.fetch();
      assert.equal(response.status(), 200);
      reached(); await gate;
      try { await route.fulfill({ response }); } finally { completed(); }
    });
    try {
      if (kind === 'quick-query') {
        await input(page).click(); await input(page).fill('架构');
        await Promise.race([arrived, new Promise((_, reject) => setTimeout(() => reject(Error('未收到真实响应')), 8000))]);
        await input(page).fill('根部说明'); await button(page, '查看全部 1 项结果').waitFor();
        await release();
        assert.equal(await page.locator('.global-search-result').count(), 1);
        assert.equal(await page.locator('.global-search-result').textContent().then(text => text.includes('根部说明')), true);
      } else {
        await page.goto(searchURL()); await ready(page, 127);
        if (kind === 'results-page') await button(page, '下一页').click();
        else await page.locator(`tr[data-id="${a.expected[2].id}"] .search-file-link`).click();
        await Promise.race([arrived, new Promise((_, reject) => setTimeout(() => reject(Error('未收到真实响应')), 8000))]);
        if (kind === 'results-page') {
          await page.getByLabel('搜索每页条数').selectOption('10'); await ready(page, 127, '架构', 1, 10);
          await release(); await ready(page, 127, '架构', 1, 10);
          assert.deepEqual(await ids(page), a.expected.slice(0, 10).map(n => n.id));
        } else {
          await page.locator('.side-nav').getByRole('button', { name: '全部文件', exact: true }).click();
          await directory(page, a, null);
          await release(); await directory(page, a, null);
        }
      }
    } finally { deliver(); }
  });
} finally {
  await browser.close();
  await writeFile(`${out}/results.json`, JSON.stringify({ scope: '真实内嵌前端 → zonevaultd → 独立 SQLite；合成元数据，无存储内容写入', binarySHA256, results }, null, 2));
}
process.exitCode = results.some(result => !result.passed) ? 1 : 0;
