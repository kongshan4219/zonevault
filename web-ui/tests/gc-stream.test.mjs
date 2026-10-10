import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import ts from 'typescript';
// 使用已有编译器装载真实 API 实现，合成 fetch 响应不连接设备。
const compile = (source) => `data:text/javascript;base64,${Buffer.from(ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2023, module: ts.ModuleKind.ESNext } }).outputText).toString('base64')}`;
const client = compile(await readFile(new URL('../src/api/client.ts', import.meta.url), 'utf8'));
const source = (await readFile(new URL('../src/api/admin.ts', import.meta.url), 'utf8')).replace('"./client"', JSON.stringify(client));
const api = await import(compile(source));
const encoder = new TextEncoder();
for (const deep of [false, true]) {
  for (const mode of ['eof', 'read-error', 'malformed', 'success', 'failure', 'terminal-no-newline', 'success-then-error']) {
    test(`${deep ? 'deep' : 'shallow'} GC ${mode}`, async () => {
      const original = globalThis.fetch;
      const result = deep ? { type: 'result', reclaimed: 1, bytesReclaimed: 10, failed: mode === 'failure' } : mode === 'failure' ? { type: 'error', code: 'IO_ERROR', message: 'synthetic failure', zonesReclaimed: 0, bytesReclaimed: 0 } : { type: 'result', zonesReclaimed: 1, bytesReclaimed: 10 };
      let step = 0;
      globalThis.fetch = async () => new Response(new ReadableStream({
        pull(controller) {
          if (step++ === 0) return controller.enqueue(encoder.encode('{"type":"progress","done":0,"total":2}\n'));
          if (mode === 'read-error') return controller.error(new TypeError('synthetic disconnect'));
          if (mode === 'eof') return controller.close();
          if (mode === 'malformed') { controller.enqueue(encoder.encode('{broken\n')); return controller.close(); }
          if (step === 2) { controller.enqueue(encoder.encode(JSON.stringify(result) + (mode === 'terminal-no-newline' ? '' : '\n'))); if (mode !== 'success-then-error') controller.close(); return; }
          controller.error(new TypeError('after terminal'));
        },

      }), { headers: { 'Content-Type': 'application/x-ndjson' } });
      try {
        const progress = [];
        const run = deep ? api.runDeepGC(50, 2, p => progress.push(p)) : api.runShallowGC(p => progress.push(p));
        if (['eof','read-error','malformed'].includes(mode)) await assert.rejects(run, api.GCStreamDisconnected);
        else if (!deep && mode === 'failure') await assert.rejects(run, api.ShallowGCFailedError);
        else { const actual = await run; assert.equal(deep ? actual.reclaimed : actual.zonesReclaimed, 1); if (deep) assert.equal(actual.failed, mode === 'failure'); }
        assert.equal(progress.length, 1);
      } finally { globalThis.fetch = original; }
    });
  }
}

for (const deep of [false, true]) for (const mode of ['headers-lost', 'json-body-lost', 'http-rejection']) {
  test(`${deep ? 'deep' : 'shallow'} GC ${mode}`, async () => {
    const original = globalThis.fetch;
    globalThis.fetch = async () => {
      if (mode === 'headers-lost') throw new TypeError('synthetic disconnect');
      if (mode === 'http-rejection') return new Response(JSON.stringify({error:{code:'GC_ALREADY_RUNNING',message:'busy'}}),{status:409});
      return new Response(new ReadableStream({start(c) { c.error(new TypeError('synthetic disconnect')); }}),{headers:{'Content-Type':'application/json'}});
    };
    try {
      const run = deep ? api.runDeepGC(50, 2) : api.runShallowGC();
      if (mode === 'http-rejection') await assert.rejects(run, e => e.code === 'GC_ALREADY_RUNNING');
      else await assert.rejects(run, api.GCStreamDisconnected);
    } finally { globalThis.fetch = original; }
  });
}
