// Session roaming client — the desktop side of the server's event bus.
//
// When another surface (a second window, VS Code, the CLI through the server)
// is driving a session, this client lets the desktop attach to the live turn:
// `attachSession` probes whether the session is mid-stream, and
// `openRoamingStream` tails the global `GET /api/events?session_id=` feed,
// unwrapping the `{session_id, event}` envelope into plain `ChatEvent`s so
// the roaming transcript renders through the same UI vocabulary as a local
// stream.

import type { ChatEvent } from './chatTypes';

/** Result of POST /api/sessions/{id}/attach — the roaming probe. */
export interface AttachInfo {
  session_id: string;
  streaming: boolean;
  events_url?: string;
  messages_url?: string;
}

/**
 * attachSession probes whether a session currently has a live turn streaming
 * on the backend. Returns null when the probe fails (backend down, session
 * gone) — callers treat "cannot tell" as "not roaming", never as an error
 * worth disrupting the UI for.
 */
export async function attachSession(
  base: string,
  sessionId: string,
  fetchImpl: typeof fetch = fetch,
): Promise<AttachInfo | null> {
  try {
    const res = await fetchImpl(`${base}/api/sessions/${sessionId}/attach`, { method: 'POST' });
    if (!res.ok) return null;
    return (await res.json()) as AttachInfo;
  } catch {
    return null;
  }
}

/** Handle for a roaming feed; `close()` aborts the underlying fetch. */
export interface RoamingHandle {
  close: () => void;
}

/**
 * openRoamingStream tails `GET /api/events?session_id=` and invokes `onEvent`
 * with the unwrapped stream events. The feed carries an envelope
 * `{session_id, event}` (one global bus serves every session); the session
 * filter is applied server-side via the query param, and the envelope is
 * stripped here. Keepalive comment frames (`: ping`) never reach `onEvent`.
 *
 * A roaming feed never errors the UI: if the connection drops, `onEvent`
 * simply stops firing — the transcript's full state remains fetchable via
 * the message history, so silence degrades gracefully instead of showing a
 * misleading error on a turn that may well be continuing elsewhere.
 */
export function openRoamingStream(
  base: string,
  sessionId: string,
  onEvent: (e: ChatEvent) => void,
  fetchImpl: typeof fetch = fetch,
): RoamingHandle {
  const ctrl = new AbortController();
  void (async () => {
    try {
      const res = await fetchImpl(`${base}/api/events?session_id=${encodeURIComponent(sessionId)}`, {
        signal: ctrl.signal,
      });
      if (!res.ok || !res.body) return;
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const lines = buf.split('\n');
        buf = lines.pop() || '';
        for (const line of lines) {
          const s = line.trim();
          if (!s.startsWith('data:')) continue; // ": connected" / ": ping" comments
          const json = s.slice(5).trim();
          if (!json) continue;
          try {
            const envelope = JSON.parse(json) as { session_id?: string; event?: ChatEvent };
            // Defensive: a future server may multiplex more sessions onto the
            // feed even when a filter is set — only forward our own.
            if (envelope.session_id && envelope.session_id !== sessionId) continue;
            if (envelope.event) onEvent(envelope.event);
          } catch { /* skip malformed frame */ }
        }
      }
    } catch {
      // AbortError on close(), or a dropped connection — see the doc note:
      // roaming silence degrades gracefully, it never errors the UI.
    }
  })();
  return {
    close: () => {
      try { ctrl.abort(); } catch { /* already closed */ }
    },
  };
}
