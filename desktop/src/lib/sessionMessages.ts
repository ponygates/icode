// Session-message persistence via the backend REST API.
//
// The desktop UI has several local-only helpers (# memory, ! shell, fork,
// clear) that mutate the zustand session state in memory. To keep history in
// sync across the CLI and desktop (which share the same SQLite
// DB), every such mutation is also flushed through the message-level API.
// These thin wrappers centralize that contract so the calls are testable and
// the pages stay readable. fetch is injectable for tests.

import type { Message } from '../stores/appStore';

export type { Message };
export type PersistableMessage = Omit<Message, 'timestamp'> & { timestamp?: number };

function messagePayload(msg: PersistableMessage) {
  return {
    id: msg.id, role: msg.role, content: msg.content,
    timestamp: msg.timestamp !== undefined ? new Date(msg.timestamp).toISOString() : undefined,
    attachments: msg.attachments, tool_calls: msg.tool_calls, tool_id: msg.tool_id,
    metadata: msg.metadata, thinking: msg.thinking, thinking_signature: msg.thinking_signature,
  };
}

// Append a message to a session (POST). Missing id is assigned server-side.
export function apiAppendMessage(
  base: string,
  sessionId: string,
  msg: PersistableMessage,
  fetchImpl: typeof fetch = fetch,
): Promise<Response> {
  return fetchImpl(`${base}/api/sessions/${sessionId}/messages`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(messagePayload(msg)),
  });
}

// Update a message in place (PUT /messages/{id}). The server replaces the
// stored row, so send the complete message rather than clearing rich fields
// such as attachments, tool calls and thinking metadata as a side effect.
export function apiUpdateMessage(
  base: string,
  sessionId: string,
  msgId: string,
  msg: PersistableMessage,
  fetchImpl: typeof fetch = fetch,
): Promise<Response> {
  return fetchImpl(`${base}/api/sessions/${sessionId}/messages/${msgId}`, {
    method: 'PUT',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(messagePayload({ ...msg, id: msgId })),
  });
}

export type ForkedSession = {
  id: string;
  title: string;
  model_id: string;
  provider_name: string;
  created_at: string;
  messages: Array<Omit<PersistableMessage, 'role'> & { timestamp: string; role: string }>;
};

// Atomically branch a session on the server. Unlike the old per-message fan-out,
// one failed request cannot leave a half-copied transcript behind.
export async function apiForkSession(
  base: string,
  sourceSessionId: string,
  throughId: string | undefined,
  fetchImpl: typeof fetch = fetch,
): Promise<ForkedSession> {
  const response = await fetchImpl(`${base}/api/sessions/${sourceSessionId}/fork`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ through_id: throughId }),
  });
  if (!response.ok) {
    let detail = '';
    try { detail = (await response.json()).error || ''; } catch { /* non-JSON error */ }
    throw new Error(detail || `fork failed (${response.status})`);
  }
  return response.json();
}

// Branch point: everything up to and including `throughId`. Returns null when
// that message is no longer in the list, so a stale click can't silently fork
// the whole session instead of the intended prefix.
export function sliceThrough<T extends { id: string }>(
  messages: T[],
  throughId?: string,
): T[] | null {
  if (!throughId) return messages;
  const idx = messages.findIndex((m) => m.id === throughId);
  return idx < 0 ? null : messages.slice(0, idx + 1);
}

// Wipe a session's messages server-side so a cleared chat does not resurrect
// in the CLI.
export function apiClearSession(
  base: string,
  sessionId: string,
  fetchImpl: typeof fetch = fetch,
): Promise<Response> {
  return fetchImpl(`${base}/api/sessions/${sessionId}/clear`, { method: 'POST' });
}