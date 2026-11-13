// Unit tests for src/pure.ts — run with `npm test` (compiles first, then
// `node --test test/`). Zero dependencies: node:test + node:assert only.
// These cover the extension's pure logic; vscode-API behavior is not tested
// here (needs a VS Code integration host).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import pure from '../dist/pure.js';

const { extractFencedCode, parsePortInfo, parseRegistryEntry, registryFilePath, SSEParser, getNonce } = pure;

// ── extractFencedCode ────────────────────────────────────────────────────────

test('extractFencedCode: fence with language tag', () => {
  assert.equal(extractFencedCode('```js\nconst a = 1;\n```'), 'const a = 1;');
});

test('extractFencedCode: fence without language tag', () => {
  assert.equal(extractFencedCode('```\nhello\n```'), 'hello');
});

test('extractFencedCode: language tag with + (c++)', () => {
  assert.equal(extractFencedCode('```c++\nint x;\n```'), 'int x;');
});

test('extractFencedCode: CRLF line endings', () => {
  assert.equal(extractFencedCode('```ts\r\nlet x = 1;\r\n```'), 'let x = 1;');
});

test('extractFencedCode: strips exactly one trailing newline', () => {
  assert.equal(extractFencedCode('```\na\n\n```'), 'a\n');
});

test('extractFencedCode: no fence returns null', () => {
  assert.equal(extractFencedCode('just prose, no code'), null);
});

test('extractFencedCode: inline fence without newline returns null', () => {
  assert.equal(extractFencedCode('```js code```'), null);
});

test('extractFencedCode: picks the first fence when several exist', () => {
  const text = 'before\n```python\nfirst\n```\nmiddle\n```js\nsecond\n```\nafter';
  assert.equal(extractFencedCode(text), 'first');
});

test('extractFencedCode: prose around the fence is ignored', () => {
  assert.equal(extractFencedCode('Here you go:\n```go\nfmt.Println()\n```\nEnjoy!'), 'fmt.Println()');
});

test('extractFencedCode: empty fence yields empty string, not null', () => {
  assert.equal(extractFencedCode('```\n```'), '');
});

// ── parsePortInfo ────────────────────────────────────────────────────────────

test('parsePortInfo: JSON port + token (backends >= v0.1.3)', () => {
  assert.deepEqual(parsePortInfo('{"port":57356,"token":"abc123"}'), { port: 57356, token: 'abc123' });
});

test('parsePortInfo: JSON port given as a string', () => {
  assert.deepEqual(parsePortInfo('{"port":"8080","token":"t"}'), { port: 8080, token: 't' });
});

test('parsePortInfo: JSON without token yields empty token', () => {
  assert.deepEqual(parsePortInfo('{"port":3000}'), { port: 3000, token: '' });
});

test('parsePortInfo: non-string token is discarded', () => {
  assert.deepEqual(parsePortInfo('{"port":3000,"token":42}'), { port: 3000, token: '' });
});

test('parsePortInfo: legacy bare port number (regression: bare numbers are valid JSON)', () => {
  assert.deepEqual(parsePortInfo('57356'), { port: 57356, token: '' });
});

test('parsePortInfo: surrounding whitespace is tolerated', () => {
  assert.deepEqual(parsePortInfo('  8080 \n'), { port: 8080, token: '' });
  assert.deepEqual(parsePortInfo('\n{"port":8080}\n'), { port: 8080, token: '' });
});

test('parsePortInfo: empty / garbage / portless JSON return null', () => {
  assert.equal(parsePortInfo(''), null);
  assert.equal(parsePortInfo('   \n'), null);
  assert.equal(parsePortInfo('not a port'), null);
  assert.equal(parsePortInfo('{"token":"x"}'), null);
  assert.equal(parsePortInfo('null'), null);
  assert.equal(parsePortInfo('[1,2]'), null);
});

// ── parseRegistryEntry / registryFilePath (multi-instance registry) ─────────

test('parseRegistryEntry: full record roundtrip', () => {
  const raw = JSON.stringify({ port: 58001, token: 'tok-b', pid: 4242, cwd: 'E:\\work\\b', started: '2026-11-13T08:00:00Z' });
  assert.deepEqual(parseRegistryEntry(raw), { port: 58001, token: 'tok-b', cwd: 'E:\\work\\b', pid: 4242 });
});

test('parseRegistryEntry: missing optional fields fall back to defaults', () => {
  assert.deepEqual(parseRegistryEntry('{"port":8080}'), { port: 8080, token: '', cwd: '', pid: 0 });
});

test('parseRegistryEntry: invalid bodies return null', () => {
  assert.equal(parseRegistryEntry(''), null);
  assert.equal(parseRegistryEntry('garbage'), null);
  assert.equal(parseRegistryEntry('{"token":"x"}'), null);   // no port
  assert.equal(parseRegistryEntry('{"port":0}'), null);      // port must be > 0
  assert.equal(parseRegistryEntry('{"port":-1}'), null);
  assert.equal(parseRegistryEntry('null'), null);
});

test('registryFilePath: sha256(cwd) filename matches backend layout', async () => {
  const crypto = await import('node:crypto');
  const path = await import('node:path');
  const cwd = 'E:\\work\\project-a';
  const want = path.join('T', 'icode', 'registry', crypto.createHash('sha256').update(cwd).digest('hex') + '.json');
  assert.equal(registryFilePath('T', cwd), want);
});

test('registryFilePath: different cwds map to different records', () => {
  assert.notEqual(registryFilePath('T', 'E:\\a'), registryFilePath('T', 'E:\\b'));
});

// ── SSEParser ────────────────────────────────────────────────────────────────

test('SSEParser: single complete event', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('data: {"type":"text","content":"hi"}\n\n'), [
    { type: 'text', content: 'hi' },
  ]);
});

test('SSEParser: event split across chunks', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('data: {"type":"te'), []);
  assert.deepEqual(p.push('xt","content":"hi"}\n'), []);
  assert.deepEqual(p.push('\n'), [{ type: 'text', content: 'hi' }]);
});

test('SSEParser: several events in one chunk, in order', () => {
  const p = new SSEParser();
  const evs = p.push('data: {"n":1}\n\ndata: {"n":2}\n\ndata: {"n":3}\n\n');
  assert.deepEqual(evs, [{ n: 1 }, { n: 2 }, { n: 3 }]);
});

test('SSEParser: incomplete tail is buffered until the next push', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('data: {"n":1}\n\ndata: {"n":'), [{ n: 1 }]);
  assert.deepEqual(p.push('2}\n\n'), [{ n: 2 }]);
});

test('SSEParser: non-data blocks are skipped', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push(': keep-alive\n\nevent: ping\n\ndata: {"ok":true}\n\n'), [{ ok: true }]);
});

test('SSEParser: malformed JSON is skipped without killing the stream', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('data: {broken\n\ndata: {"ok":true}\n\n'), [{ ok: true }]);
});

test('SSEParser: empty data payload is skipped', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('data:\n\ndata: \n\ndata: {"ok":1}\n\n'), [{ ok: 1 }]);
});

test('SSEParser: whitespace around the block is tolerated', () => {
  const p = new SSEParser();
  assert.deepEqual(p.push('  data: {"ok":1}  \n\n'), [{ ok: 1 }]);
});

// ── getNonce ─────────────────────────────────────────────────────────────────

test('getNonce: 32 alphanumeric chars', () => {
  const n = getNonce();
  assert.equal(n.length, 32);
  assert.match(n, /^[A-Za-z0-9]{32}$/);
});

test('getNonce: successive calls differ', () => {
  assert.notEqual(getNonce(), getNonce());
});