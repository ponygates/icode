'use strict';

const fs = require('fs');
const path = require('path');
const http = require('http');
const os = require('os');
const { spawn } = require('child_process');
const pty = require('@homebridge/node-pty-prebuilt-multiarch');
const { Terminal } = require('@xterm/headless');

const repo = path.resolve(__dirname, '..', '..');
const artifactRoot = path.join(__dirname, '.artifacts');
const tempRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'icode-conpty-'));
const home = path.join(tempRoot, 'home');
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
const results = [];

function record(name, passed, detail, latency = 0) {
  const item = { name, passed, detail, latency_ms: Math.round(latency * 1000) / 1000, timestamp: new Date().toISOString() };
  results.push(item);
  console.log(JSON.stringify(item));
}

function cleanEnv(overrides) {
  const env = {};
  for (const [key, value] of Object.entries(process.env)) {
    const upper = key.toUpperCase();
    if (upper.includes('API_KEY') || upper.includes('TOKEN') || upper.includes('SECRET') ||
        upper.includes('PASSWORD') || upper.includes('AUTH') || upper.startsWith('ICODE_')) continue;
    env[key] = value;
  }
  return Object.assign(env, overrides);
}

function startMockProvider() {
  const requests = [];
  const server = http.createServer((req, res) => {
    if (req.url === '/v1/models') {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ object: 'list', data: [{ id: 'openrouter/free', object: 'model' }] }));
      return;
    }
    if (req.url !== '/v1/chat/completions') {
      res.writeHead(404); res.end(); return;
    }
    let body = '';
    req.on('data', chunk => { body += chunk; });
    req.on('end', () => {
      let parsed;
      try { parsed = JSON.parse(body); } catch (_) { res.writeHead(400); res.end(); return; }
      let lastUser = '';
      for (const msg of parsed.messages || []) {
        if (msg.role === 'user') {
          lastUser = typeof msg.content === 'string' ? msg.content : JSON.stringify(msg.content || '');
        }
      }
      requests.push({ lastUser, at: Date.now() });
      if (process.env.CONPTY_DEBUG) console.log(JSON.stringify({ type: 'mock-request', lastUser }));
      res.writeHead(200, {
        'Content-Type': 'text/event-stream',
        'Cache-Control': 'no-cache',
        'Connection': 'keep-alive',
      });
      res.flushHeaders();
      const send = obj => res.write(`data: ${JSON.stringify(obj)}\n\n`);
      if (process.env.CONPTY_DEBUG) console.log(JSON.stringify({ type: 'mock-stream-open', lastUser }));
      if (lastUser.includes('permission')) {
        send({ choices: [{ index: 0, delta: { tool_calls: [{ index: 0, id: 'call_conpty', type: 'function', function: { name: 'bash', arguments: '' } }] } }] });
        send({ choices: [{ index: 0, delta: { tool_calls: [{ index: 0, function: { arguments: JSON.stringify({ command: 'echo conpty-permission' }) } }] } }] });
        send({ choices: [{ index: 0, delta: {}, finish_reason: 'tool_calls' }] });
        res.end('data: [DONE]\n\n');
        return;
      }
      let i = 0;
      const streamKey = lastUser.toUpperCase().replace(/[^A-Z0-9]/g, '').slice(0, 24) || 'STREAM';
      const timer = setInterval(() => {
        if (res.destroyed || res.writableEnded) { clearInterval(timer); return; }
        send({ choices: [{ index: 0, delta: { content: `MOCK${streamKey}${String(i).padStart(2, '0')}\n` } }] });
        if (process.env.CONPTY_DEBUG && i === 0) console.log(JSON.stringify({ type: 'mock-first-token', destroyed: res.destroyed, ended: res.writableEnded }));
        i += 1;
        if (i >= 60) {
          clearInterval(timer);
          send({ choices: [{ index: 0, delta: {}, finish_reason: 'stop' }], usage: { prompt_tokens: 5, completion_tokens: 60, total_tokens: 65 } });
          res.end('data: [DONE]\n\n');
        }
      }, 100);
      res.on('close', () => {
        clearInterval(timer);
        if (process.env.CONPTY_DEBUG) console.log(JSON.stringify({ type: 'mock-stream-close', lastUser, sent: i }));
      });
    });
  });
  return new Promise(resolve => {
    server.listen(0, '127.0.0.1', () => {
      const addr = server.address();
      resolve({ server, requests, url: `http://127.0.0.1:${addr.port}/v1` });
    });
  });
}

function startWindowMonitor() {
  const child = spawn(process.env.ICODE_WINDOWMON || path.join(artifactRoot, 'windowmon.exe'), [], { windowsHide: true, stdio: ['ignore', 'pipe', 'pipe'] });
  const state = { baseline: null, added: [], ready: false };
  let buffer = '';
  child.stdout.setEncoding('utf8');
  child.stdout.on('data', chunk => {
    buffer += chunk;
    for (;;) {
      const idx = buffer.indexOf('\n');
      if (idx < 0) break;
      const line = buffer.slice(0, idx).trim();
      buffer = buffer.slice(idx + 1);
      if (!line) continue;
      try {
        const item = JSON.parse(line);
        if (item.type === 'baseline') { state.baseline = item.windows; state.ready = true; }
        if (item.type === 'new') state.added.push(item.window);
      } catch (_) {}
    }
  });
  child.stderr.resume();
  return { child, state };
}

async function waitUntil(predicate, timeout, label) {
  const start = performance.now();
  while (performance.now() - start < timeout) {
    if (predicate()) return performance.now() - start;
    await sleep(10);
  }
  throw new Error(`timeout waiting for ${label}`);
}

async function main() {
  fs.mkdirSync(artifactRoot, { recursive: true });
  fs.mkdirSync(home, { recursive: true });
  const mock = await startMockProvider();
  const config = `language: en
security_level: unrestricted
history_persist: false
update:
  auto_update: false
logging:
  level: "off"
notify:
  enabled: true
mcp_import_workbuddy: false
lsp:
  enabled: false
defaults:
  provider: openrouter
  model: openrouter/free
  mode: agent
providers:
  openrouter:
    api_key: conpty-dummy
    api_base: ${mock.url}
    timeout_sec: 10
tui:
  bell: true
  mouse: true
`;
  fs.writeFileSync(path.join(tempRoot, '.icoderc.yaml'), config, { mode: 0o600 });

  const env = cleanEnv({
    HOME: home,
    USERPROFILE: home,
    XDG_CONFIG_HOME: path.join(home, '.config'),
    ICODE_LANG: 'en',
    ICODE_TUI_KEYTRACE: '1',
    ICODE_TRACE: '1',
    ICODE_MANAGED_CONFIG: path.join(tempRoot, 'no-managed-policy.yaml'),
    HTTP_PROXY: '',
    HTTPS_PROXY: '',
    ALL_PROXY: '',
    NO_PROXY: '127.0.0.1,localhost',
  });
  const term = pty.spawn(process.env.ICODE_BIN || path.join(repo, 'icode.exe'), [], {
    name: 'xterm-256color',
    cols: 140,
    rows: 45,
    cwd: tempRoot,
    env,
    useConpty: true,
  });
  let output = '';
  let exited = false;
  const screen = new Terminal({ cols: 140, rows: 45, scrollback: 2000, allowProposedApi: true });
  term.onData(data => { output += data; screen.write(data); });
  term.onExit(({ exitCode, signal }) => { exited = true; console.log(JSON.stringify({ type: 'exit', exitCode, signal })); });

  const screenText = () => {
    const buffer = screen.buffer.active;
    const lines = [];
    // Only inspect the live viewport. Walking thousands of scrollback lines on
    // every 10ms poll can starve node-pty reads, backpressure the child's stdout,
    // and make a responsive input path look wedged.
    for (let i = buffer.viewportY; i < buffer.viewportY + screen.rows; i += 1) {
      lines.push(buffer.getLine(i)?.translateToString(true) || '');
    }
    return lines.join('\n');
  };
  const countOnScreen = needle => screenText().split(needle).length - 1;
  const waitForScreen = (needle, timeout, label = needle) => waitUntil(() => screenText().includes(needle), timeout, label);
  let activeStreamMarker = '';
  let interruptWriteBaseline = 0;
  const interruptWriteCount = () => {
    try {
      return (fs.readFileSync(path.join(home, '.icode', 'cli.log'), 'utf8').match(/\[tui\] render: interrupt-write/g) || []).length;
    } catch (_) { return 0; }
  };
  const markInterruptBaseline = () => { interruptWriteBaseline = interruptWriteCount(); };
  // The interrupting notice and the completed notice can be painted in the same
  // ConPTY read, before xterm exposes either one. The caller captures offset
  // immediately before sending the key, so raw output after that point is the
  // authoritative evidence. Do not anchor on the stream token: a later full
  // transcript repaint can repeat that token after the transient notice.
  // ConPTY occasionally drops a rapid full-screen frame; the keytrace write
  // record is secondary evidence that the process emitted the acknowledgement.
  const hasNewInterrupt = (offset, previousScreenCount = 0) =>
    output.slice(offset).includes('正在中断') || countOnScreen('正在中断') > previousScreenCount ||
    interruptWriteCount() > interruptWriteBaseline;
  const finishEsc = async name => {
    const offset = output.length;
    const before = countOnScreen('正在中断');
    markInterruptBaseline();
    const start = performance.now();
    term.write('\x1b');
    let latency;
    try {
      latency = await waitUntil(() => hasNewInterrupt(offset, before), 2000, `${name} interrupt feedback`);
    } catch (err) {
      const delta = output.slice(offset);
      const anchorAt = activeStreamMarker ? delta.lastIndexOf(activeStreamMarker) : -1;
      fs.writeFileSync(path.join(artifactRoot, 'esc-detector-failure.json'), JSON.stringify({
        name,
        offset,
        outputLength: output.length,
        marker: activeStreamMarker,
        anchorAt,
        deltaTail: delta.slice(-6000),
        screen: screenText(),
      }, null, 2));
      throw err;
    }
    await sleep(350);
    return latency;
  };
  const startStream = async (name, prompt) => {
    term.write('\x15');
    await sleep(50);
    const requestIndex = mock.requests.length;
    term.write(`${prompt}\r`);
    await waitUntil(() => mock.requests.length > requestIndex, 8000, `${name} mock request`);
    const key = prompt.toUpperCase().replace(/[^A-Z0-9]/g, '');
    activeStreamMarker = `MOCK${key}`;
    await waitForScreen(`MOCK${key}00`, 8000, `${name} stream token`);
    await sleep(150);
  };

  let monitor = null;
  try {
    await waitForScreen('Welcome back!', 20000, 'welcome screen');
    record('conpty-raw-mode', true, 'node-pty ConPTY hosted icode.exe and reached the interactive welcome screen');

    // Automatic completion must be usable without Tab: typing opens the panel,
    // an arrow changes the highlighted row, and the first Enter only accepts the
    // candidate into the draft. A second Enter on an exact command dispatches it.
    term.write('/');
    await waitForScreen('/help', 3000, 'automatic slash suggestions');
    const completionRequestIndex = mock.requests.length;
    term.write('\x1b[B');
    await sleep(80);
    term.write('\r');
    await waitUntil(() => screenText().split('\n').some(line => /│ \/[a-z]/.test(line)), 3000, 'arrow-selected slash draft');
    if (mock.requests.length !== completionRequestIndex) {
      throw new Error('selection Enter dispatched a command instead of accepting the candidate');
    }
    term.write('\x15');
    await waitUntil(() => !screenText().split('\n').some(line => /│ \/[a-z]/.test(line)), 3000, 'clear accepted slash draft');
    term.write('/mode');
    await waitForScreen('/mode', 3000, 'exact mode command suggestion');
    term.write('\r');
    await waitForScreen('当前模式', 3000, 'exact command dispatch');
    record('autocomplete-arrows-enter', true, 'automatic suggestions opened without Tab; ↑/↓ + Enter accepted a draft; exact Enter dispatched locally');

    if (process.env.CONPTY_FOCUS === 'wheel') {
      await startStream('focus-wheel', 'focuswheel');
      term.write('\x1b[<64;10;10M');
      await waitForScreen('MOCKFOCUSWHEEL03', 3000, 'focus wheel stream continuation');
      await sleep(300);
      const offset = output.length;
      const before = countOnScreen('正在中断');
      markInterruptBaseline();
      term.write('\x1b');
      try {
        const latency = await waitUntil(() => hasNewInterrupt(offset, before), 1500, 'focused wheel cleanup Esc');
        record('focus-wheel-cleanup', true, 'first Esc interrupted after wheel', latency);
      } catch (firstError) {
        const retryOffset = output.length;
        term.write('\x1b');
        let retried = false;
        try {
          await waitUntil(() => hasNewInterrupt(retryOffset, before), 1500, 'retry wheel cleanup Esc');
          retried = true;
        } catch (_) {}
        record('focus-wheel-cleanup', false, `first Esc failed; second Esc interrupted=${retried}; screen=${JSON.stringify(screenText().slice(-2500))}`);
        throw firstError;
      }
      return;
    }

    await startStream('esc-alone', 'stream one');
    const latency = await finishEsc('esc-alone');
    record('esc-alone', true, 'lone Esc interrupted streaming and painted immediate feedback', latency);

    await startStream('esc-then-key', 'stream two');
    const escKeyStart = performance.now();
    const escKeyOffset = output.length;
    const beforeEscKey = countOnScreen('正在中断');
    markInterruptBaseline();
    term.write('\x1bx');
    const escKeyLatency = await waitUntil(() => hasNewInterrupt(escKeyOffset, beforeEscKey), 2000, 'ESC+x interrupt feedback');
    await sleep(350);
    const requestIndex = mock.requests.length;
    term.write('MARKER\r');
    await waitUntil(() => mock.requests.length > requestIndex, 5000, 'post-interrupt submitted prompt');
    activeStreamMarker = 'MARKER';
    const submitted = mock.requests[mock.requests.length - 1].lastUser;
    const clean = submitted === 'MARKER';
    record('esc-then-key', clean, `ESC+x interrupted in ${Math.round(escKeyLatency)}ms; submitted follow-up prompt was ${JSON.stringify(submitted)}`, performance.now() - escKeyStart);
    if (!clean) throw new Error('ESC+x queued the follow-up key into the draft');
    await finishEsc('esc-then-key-cleanup');

    await startStream('shift-tab-streaming', 'stream three');
    term.write('\x1b[Z');
    await waitForScreen('[yolo]', 2000, 'yolo mode indicator');
    record('shift-tab-streaming', true, 'Shift+Tab changed agent -> yolo while streaming');
    await finishEsc('shift-tab-cleanup');
    for (const expected of ['[auto]', '[plan]', '[agent]']) {
      term.write('\x1b[Z');
      await waitForScreen(expected, 2000, `${expected} mode indicator`);
    }

    await startStream('wheel-burst', 'stream four');
    const beforeBurst = countOnScreen('正在中断');
    markInterruptBaseline();
    const burstOffset = output.length;
    term.write('\x1b[<64;10;10M');
    await waitForScreen('MOCKSTREAMFOUR03', 2000, 'wheel-burst stream continuation');
    await sleep(300);
    const burstNoInterrupt = !hasNewInterrupt(burstOffset, beforeBurst);
    const burstNoLeak = !screenText().includes('64;10;10M');
    record('wheel-burst', burstNoInterrupt && burstNoLeak, `interrupt=${!burstNoInterrupt}, coordinate_leak=${!burstNoLeak}`);
    if (!burstNoInterrupt || !burstNoLeak) throw new Error('wheel burst regressed');
    await finishEsc('wheel-burst-cleanup');

    // A synthetic SGR report split across two ConPTY writes is rewritten by
    // conhost (the prefix is consumed and only the printable tail reaches the
    // child). That is a host-transport artifact, not the production byte
    // pipeline. The same 40ms split is covered by TestReproWheelStreamingSplit
    // and TestReproWheelStreamingThenLoneEsc against io.Pipe.
    const splitGoPassed = process.env.ICODE_CONPTY_SPLIT_GO === '1';
    record('wheel-split-boundary', splitGoPassed, splitGoPassed
      ? '40ms split covered by full production-pump Go regressions; not synthesized through conhost'
      : 'targeted Go split-wheel regressions were not run');
    if (!splitGoPassed) throw new Error('run scripts/conpty/run.ps1 to execute the split-wheel Go regressions');

    monitor = startWindowMonitor();
    await waitUntil(() => monitor.state.ready, 3000, 'window monitor baseline');
    term.write('\x15');
    await sleep(50);
    const permissionRequestIndex = mock.requests.length;
    term.write('permission\r');
    await waitUntil(() => mock.requests.length > permissionRequestIndex, 5000, 'permission mock request');
    await waitForScreen('Needs approval', 5000, 'permission prompt');
    await sleep(2500);
    const added = monitor.state.added.slice();
    const relevant = added.filter(w => /powershell|conhost|icode/i.test(w.exe || ''));
    record('permission-no-console-window', relevant.length === 0, `new visible console windows: ${JSON.stringify(added)}`);
    if (relevant.length) throw new Error('permission notification created a visible console window');
  } catch (err) {
    record('acceptance', false, err.stack || String(err));
    fs.writeFileSync(path.join(artifactRoot, 'last-screen.log'), output);
    if (output.length < 1000) fs.writeFileSync(path.join(artifactRoot, 'startup-failure.log'), output);
    throw err;
  } finally {
    if (monitor) monitor.child.kill();
    if (!exited) {
      try { term.write('\x03'); } catch (_) {}
      await sleep(300);
      try { term.kill(); } catch (_) {}
      try { await waitUntil(() => exited, 3000, 'ConPTY child exit'); } catch (_) {}
    }
    await new Promise(resolve => mock.server.close(resolve));
    fs.writeFileSync(path.join(artifactRoot, 'acceptance-results.json'), JSON.stringify(results, null, 2));
    screen.dispose();
    if (!process.env.CONPTY_KEEP_WORK) {
      fs.rmSync(tempRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
    }
  }
}

main().catch(err => {
  console.error(err.stack || err);
  process.exitCode = 1;
});
