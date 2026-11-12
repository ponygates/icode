// Session roaming client tests: attach probe + /api/events tailing.
//
// The roaming feed wraps events in a `{session_id, event}` envelope and
// interleaves SSE comment keepalives — the client must strip both correctly
// and never leak another session's events through the filter.

import { describe, expect, it, vi } from 'vitest';
import { attachSession, openRoamingStream } from './sessionRoaming';
import type { ChatEvent } from './chatTypes';

/** Build an SSE ReadableStream body from raw frames. */
function sseBody(frames: string[]): ReadableStream<Uint8Array> {
  const enc = new TextEncoder();
  let i = 0;
  return new ReadableStream({
    pull(ctrl) {
      if (i >= frames.length) { ctrl.close(); return; }
      ctrl.enqueue(enc.encode(frames[i++]));
    },
  });
}

describe('attachSession', () => {
  it('returns the streaming probe result', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ session_id: 's1', streaming: true }), { status: 200 }),
    );
    const info = await attachSession('http://x', 's1', fetchImpl as unknown as typeof fetch);
    expect(fetchImpl).toHaveBeenCalledWith('http://x/api/sessions/s1/attach', { method: 'POST' });
    expect(info?.streaming).toBe(true);
    expect(info?.session_id).toBe('s1');
  });

  it('returns null on non-OK (unknown session → 404)', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(new Response('not found', { status: 404 }));
    expect(await attachSession('http://x', 'nope', fetchImpl as unknown as typeof fetch)).toBeNull();
  });

  it('returns null when the backend is unreachable', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('fetch failed'));
    expect(await attachSession('http://x', 's1', fetchImpl as unknown as typeof fetch)).toBeNull();
  });
});

describe('openRoamingStream', () => {
  it('unwraps the {session_id, event} envelope and skips comment frames', async () => {
    const events: ChatEvent[] = [];
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response(
        sseBody([
          ': connected\n\n',
          'data: {"session_id":"s1","event":{"type":"text","content":"你好"}}\n\n',
          ': ping\n\n',
          'data: {"session_id":"s1","event":{"type":"done"}}\n\n',
        ]),
        { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
      ),
    );
    const handle = openRoamingStream('http://x', 's1', (e) => events.push(e), fetchImpl as unknown as typeof fetch);
    // The reader loop runs as a microtask chain; poll briefly for completion.
    await vi.waitFor(() => expect(events.length).toBe(2), { timeout: 2000 });
    expect(events[0]).toEqual({ type: 'text', content: '你好' });
    expect(events[1]).toEqual({ type: 'done' });
    handle.close();
  });

  it('drops events belonging to another session', async () => {
    const events: ChatEvent[] = [];
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response(
        sseBody([
          'data: {"session_id":"other","event":{"type":"text","content":"别人的"}}\n\n',
          'data: {"session_id":"s1","event":{"type":"text","content":"我的"}}\n\n',
        ]),
        { status: 200 },
      ),
    );
    const handle = openRoamingStream('http://x', 's1', (e) => events.push(e), fetchImpl as unknown as typeof fetch);
    await vi.waitFor(() => expect(events.length).toBe(1), { timeout: 2000 });
    expect(events[0]).toEqual({ type: 'text', content: '我的' });
    handle.close();
  });

  it('survives malformed frames without losing later events', async () => {
    const events: ChatEvent[] = [];
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response(
        sseBody([
          'data: {not json\n\n',
          'data: {"session_id":"s1","event":{"type":"text","content":"ok"}}\n\n',
        ]),
        { status: 200 },
      ),
    );
    const handle = openRoamingStream('http://x', 's1', (e) => events.push(e), fetchImpl as unknown as typeof fetch);
    await vi.waitFor(() => expect(events.length).toBe(1), { timeout: 2000 });
    expect(events[0]).toEqual({ type: 'text', content: 'ok' });
    handle.close();
  });

  it('is a silent no-op when the feed request fails', async () => {
    const onEvent = vi.fn();
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('fetch failed'));
    const handle = openRoamingStream('http://x', 's1', onEvent, fetchImpl as unknown as typeof fetch);
    // Give the rejected async loop a chance to run.
    await new Promise((r) => setTimeout(r, 20));
    expect(onEvent).not.toHaveBeenCalled();
    expect(() => handle.close()).not.toThrow();
  });
});
