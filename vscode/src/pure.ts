// Pure helpers for the extension host — NO vscode imports in this file, so it
// compiles to plain CommonJS that node:test can exercise directly
// (see test/pure.test.mjs). Anything touching the vscode API stays in
// extension.ts. Node built-ins (crypto, path) are fine here.

import { createHash } from 'crypto';
import * as path from 'path';

/** Pull the first fenced code block out of a model reply; null when there is
 *  none (callers abort the edit rather than paste prose over the selection). */
export function extractFencedCode(text: string): string | null {
  const m = text.match(/```[a-zA-Z0-9_+-]*\r?\n([\s\S]*?)```/);
  if (m) { return m[1].replace(/\r?\n$/, ''); }
  return null;
}

export interface PortInfo {
  port: number;
  token: string;
}

/** Parse a port-file body: JSON {"port":N,"token":"..."} (backends ≥ v0.1.3)
 *  or a legacy bare port number. Returns null when neither parses.
 *
 *  A bare number is itself valid JSON, so the legacy fallback must sit
 *  OUTSIDE the JSON.parse path and only object-shaped JSON may take the
 *  token branch — otherwise "57356" would parse as JSON, find no .port,
 *  and be rejected instead of read as a legacy port. */
export function parsePortInfo(raw: string): PortInfo | null {
  const s = raw.trim();
  if (!s) { return null; }
  try {
    const obj = JSON.parse(s);
    if (obj && typeof obj === 'object') {
      const n = parseInt(obj.port, 10);
      if (!isNaN(n)) {
        return { port: n, token: typeof obj.token === 'string' ? obj.token : '' };
      }
    }
  } catch { /* not JSON — legacy plain-number file */ }
  const n = parseInt(s, 10);
  return isNaN(n) ? null : { port: n, token: '' };
}

export interface RegistryEntry {
  port: number;
  token: string;
  cwd: string;
  pid: number;
}

/** Parse a multi-instance registry record
 * (`%TEMP%/icode/registry/<sha256(cwd)>.json`). Returns null when the body is
 * not a usable record — callers treat the registry as a hint and fall back
 * to the legacy port file. */
export function parseRegistryEntry(raw: string): RegistryEntry | null {
  const s = raw.trim();
  if (!s) { return null; }
  try {
    const obj = JSON.parse(s);
    if (obj && typeof obj === 'object') {
      const port = parseInt(obj.port, 10);
      if (isNaN(port) || port <= 0) { return null; }
      return {
        port,
        token: typeof obj.token === 'string' ? obj.token : '',
        cwd: typeof obj.cwd === 'string' ? obj.cwd : '',
        pid: parseInt(obj.pid, 10) || 0,
      };
    }
  } catch { /* not JSON */ }
  return null;
}

/** Registry record path for a given workspace folder. MUST stay in sync with
 * the backend's internal/server/registry.go: sha256(cwd) hex + ".json" under
 * %TEMP%/icode/registry/. */
export function registryFilePath(tmpDir: string, cwd: string): string {
  const key = createHash('sha256').update(cwd).digest('hex');
  return path.join(tmpDir, 'icode', 'registry', `${key}.json`);
}

/** Incremental parser for the /api/chat SSE wire format: blank-line-separated
 *  blocks whose payload is a `data:` JSON line. Feed raw network chunks; each
 *  push returns the events completed by that chunk and buffers the incomplete
 *  tail. Non-data blocks and malformed JSON are skipped, matching the
 *  backend's "ignore malformed event" tolerance. */
export class SSEParser {
  private buf = '';

  push(chunk: string): any[] {
    this.buf += chunk;
    const events: any[] = [];
    let idx: number;
    while ((idx = this.buf.indexOf('\n\n')) >= 0) {
      const raw = this.buf.slice(0, idx);
      this.buf = this.buf.slice(idx + 2);
      const line = raw.trim();
      if (!line.startsWith('data:')) { continue; }
      const json = line.slice(5).trim();
      if (!json) { continue; }
      try { events.push(JSON.parse(json)); } catch { /* ignore malformed event */ }
    }
    return events;
  }
}

/** Random 32-char alphanumeric nonce for the webview CSP. */
export function getNonce(): string {
  let text = '';
  const chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
  for (let i = 0; i < 32; i++) {
    text += chars.charAt(Math.floor(Math.random() * chars.length));
  }
  return text;
}