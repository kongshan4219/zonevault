import assert from 'node:assert/strict';
import { createHash, webcrypto } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import test from 'node:test';
import ts from 'typescript';

// 使用项目已有 TypeScript 编译器载入纯工具模块，不新增测试依赖。
async function loadModule(name) {
  const source = await readFile(new URL(`../src/lib/${name}.ts`, import.meta.url), 'utf8');
  const { outputText } = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2023, module: ts.ModuleKind.ESNext } });
  return import(`data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`);
}
const { sha256HexOf } = await loadModule('sha256');
const { copyText } = await loadModule('clipboard');

test('HTTP SHA-256 matches standard library at padding and chunk boundaries', async () => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'crypto');
  Object.defineProperty(globalThis, 'crypto', { value: undefined, configurable: true });
  try {
    for (const size of [0, 1, 55, 56, 63, 64, 65, 127, 128, 129, 1000000, 1048575, 1048576, 1048577, 2097208]) {
      const bytes = Buffer.alloc(size);
      for (let i = 0; i < size; i++) bytes[i] = (i * 31 + (i >>> 8)) & 255;
      assert.equal(await sha256HexOf(new Blob([bytes])), createHash('sha256').update(bytes).digest('hex'), `size=${size}`);
    }
    assert.equal(await sha256HexOf(new Blob(['abc'])), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
    const blob = new Blob(['中文文件\u0000🙂']);
    const expected = createHash('sha256').update(Buffer.from(await blob.arrayBuffer())).digest('hex');
    assert.deepEqual(await Promise.all([sha256HexOf(blob), sha256HexOf(blob)]), [expected, expected]);
  } finally {
    if (original) Object.defineProperty(globalThis, 'crypto', original);
    else delete globalThis.crypto;
  }
});

test('HTTPS uses native digest and agrees with HTTP fallback', async () => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'crypto');
  Object.defineProperty(globalThis, 'crypto', { value: webcrypto, configurable: true });
  try {
    assert.equal(await sha256HexOf(new Blob(['abc'])), 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  } finally {
    if (original) Object.defineProperty(globalThis, 'crypto', original);
    else delete globalThis.crypto;
  }
});

test('large blob never reads the whole file at once', async () => {
  const blob = new Blob([new Uint8Array(3 * 1048576 + 55)]);
  blob.arrayBuffer = () => { throw new Error('whole-file allocation'); };
  const slice = blob.slice.bind(blob);
  blob.slice = (start, end) => {
    assert.ok(end - start <= 1048576);
    return slice(start, end);
  };
  assert.equal(await sha256HexOf(blob), createHash('sha256').update(Buffer.alloc(blob.size)).digest('hex'));
});

test('clipboard fallback reports actual result and cleans up after errors', async () => {
  const names = ['navigator', 'document', 'HTMLElement'];
  const saved = names.map((key) => Object.getOwnPropertyDescriptor(globalThis, key));
  try {
    for (const mode of ['http-success', 'http-failure', 'denied', 'throws', 'native']) {
      let removed = false, focused = false, selected = false, copied = '';
      class Element { focus() { focused = true; } }
      const input = { style: {}, value: '', select() { selected = true; }, remove() { removed = true; } };
      Object.defineProperty(globalThis, 'HTMLElement', { value: Element, configurable: true });
      Object.defineProperty(globalThis, 'navigator', { value: { clipboard: mode === 'denied' ? { writeText: async () => { throw new Error('denied'); } } : mode === 'native' ? { writeText: async (value) => { copied = value; } } : undefined }, configurable: true });
      Object.defineProperty(globalThis, 'document', { value: {
        activeElement: new Element(), body: { appendChild() {} }, createElement: () => input,
        execCommand(command) { assert.equal(command, 'copy'); assert.ok(selected); copied = input.value; if (mode === 'throws') throw new Error('blocked'); return mode !== 'http-failure'; },
      }, configurable: true });
      assert.equal(await copyText('sample'), mode !== 'http-failure' && mode !== 'throws');
      assert.equal(copied, 'sample');
      if (mode !== 'native') { assert.ok(removed); assert.ok(focused); }
    }
  } finally {
    names.forEach((key, i) => saved[i] ? Object.defineProperty(globalThis, key, saved[i]) : delete globalThis[key]);
  }
});

// 载入真实上传入口，以模拟 HTTP 响应验证免传和 multipart 两条路径共用兼容摘要。
test('HTTP upload sends the correct digest for instant and byte upload paths', async () => {
  const moduleURL = async (path) => {
    const source = await readFile(new URL(path, import.meta.url), 'utf8');
    const { outputText } = ts.transpileModule(source, { compilerOptions: { target: ts.ScriptTarget.ES2023, module: ts.ModuleKind.ESNext } });
    return `data:text/javascript;base64,${Buffer.from(outputText).toString('base64')}`;
  };
  const source = await readFile(new URL('../src/api/files.ts', import.meta.url), 'utf8');
  const linked = source.replace('"./client"', JSON.stringify(await moduleURL('../src/api/client.ts')))
    .replace('"../lib/sha256"', JSON.stringify(await moduleURL('../src/lib/sha256.ts')));
  const compiled = ts.transpileModule(linked, { compilerOptions: { target: ts.ScriptTarget.ES2023, module: ts.ModuleKind.ESNext } }).outputText;
  const { uploadFile } = await import(`data:text/javascript;base64,${Buffer.from(compiled).toString('base64')}`);
  const names = ['crypto', 'fetch', 'XMLHttpRequest'];
  const saved = names.map((key) => Object.getOwnPropertyDescriptor(globalThis, key));
  try {
    Object.defineProperty(globalThis, 'crypto', { value: undefined, configurable: true });
    for (const instant of [false, true]) {
      const file = new File(['HTTP 上传样例'], 'test.txt');
      const sha = createHash('sha256').update(Buffer.from(await file.arrayBuffer())).digest('hex');
      const accepted = { name: file.name, parentId: 'test-folder', sizeBytes: file.size };
      let hashed = false, instantCalled = false, sent = false;
      Object.defineProperty(globalThis, 'fetch', { value: async (path, init) => {
        assert.equal(path, '/api/v1/files/upload/commit');
        assert.equal(init.credentials, 'same-origin');
        assert.deepEqual(JSON.parse(init.body), { sha256: sha, parentId: 'test-folder', name: file.name });
        return Response.json(instant ? accepted : { error: { code: 'CACHE_MISS' } }, { status: instant ? 200 : 404 });
      }, configurable: true });
      class XHR {
        upload = {};
        open(method, path) { assert.equal(method, 'POST'); assert.equal(path, '/api/v1/files/upload'); }
        send(form) {
          assert.equal(this.withCredentials, true);
          assert.deepEqual([...form.keys()], ['sha256', 'parentId', 'file']);
          assert.equal(form.get('sha256'), sha);
          assert.equal(form.get('parentId'), 'test-folder');
          assert.equal(form.get('file'), file);
          sent = true;
          this.status = 202; this.responseText = JSON.stringify(accepted); this.onload();
        }
      }
      Object.defineProperty(globalThis, 'XMLHttpRequest', { value: XHR, configurable: true });
      assert.deepEqual(await uploadFile('test-folder', file, { onHashing: () => { hashed = true; }, onInstant: () => { instantCalled = true; } }), accepted);
      assert.ok(hashed); assert.equal(instantCalled, instant); assert.equal(sent, !instant);
    }
  } finally {
    names.forEach((key, i) => saved[i] ? Object.defineProperty(globalThis, key, saved[i]) : delete globalThis[key]);
  }
});
