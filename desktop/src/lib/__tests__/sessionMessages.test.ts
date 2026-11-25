import { describe, it, expect, vi } from 'vitest';
import { apiAppendMessage, apiUpdateMessage, apiForkSession, apiClearSession, sliceThrough } from '../sessionMessages';

function mockFetch() {
  const fn = vi.fn(async (_input: RequestInfo | URL, _init?: RequestInit) => (
    { ok: true, status: 200 } as Response
  ));
  const calls = () =>
    (fn.mock.calls as unknown[]).map((c) => {
      const [url, init] = c as [string, RequestInit];
      return { url, init };
    });
  return { fn, calls };
}
const mock = mockFetch;

describe('sessionMessages persistence', () => {
  it('apiAppendMessage POSTs to /messages with id/role/content', async () => {
    const { fn, calls } = mock();
    await apiAppendMessage('http://x', 's1', { id: 'a', role: 'system', content: 'hi' }, fn);

    const c = calls()[0];
    expect(c.url).toBe('http://x/api/sessions/s1/messages');
    expect(c.init.method).toBe('POST');
    expect(JSON.parse(String(c.init.body))).toEqual({ id: 'a', role: 'system', content: 'hi' });
  });

  it('apiAppendMessage preserves rich fields and encodes timestamps for Go', async () => {
    const { fn, calls } = mock();
    await apiAppendMessage('http://x', 's1', {
      id: 'a', role: 'assistant', content: '', timestamp: 0,
      attachments: [{ type: 'image', mime: 'image/png', data: 'AA==' }],
      thinking: 'reason', thinking_signature: 'sig', tool_calls: [{ id: 't' }],
    }, fn);
    const body = JSON.parse(String(calls()[0].init.body));
    expect(body.timestamp).toBe('1970-01-01T00:00:00.000Z');
    expect(body.attachments[0].data).toBe('AA==');
    expect(body.thinking).toBe('reason');
    expect(body.thinking_signature).toBe('sig');
    expect(body.tool_calls).toEqual([{ id: 't' }]);
  });

  it('apiUpdateMessage PUTs the complete message so rich fields survive replacement', async () => {
    const { fn, calls } = mock();
    await apiUpdateMessage('http://x', 's1', 'mid', {
      id: 'old-id', role: 'assistant', content: 'output', timestamp: 0,
      attachments: [{ type: 'image', mime: 'image/png', data: 'AA==' }],
      thinking: 'reason', thinking_signature: 'sig', tool_calls: [{ id: 't' }],
      tool_id: 't', metadata: { model: 'test-model' },
    }, fn);
    const c = calls()[0];
    expect(c.url).toBe('http://x/api/sessions/s1/messages/mid');
    expect(c.init.method).toBe('PUT');
    expect(JSON.parse(String(c.init.body))).toEqual({
      id: 'mid', role: 'assistant', content: 'output', timestamp: '1970-01-01T00:00:00.000Z',
      attachments: [{ type: 'image', mime: 'image/png', data: 'AA==' }],
      thinking: 'reason', thinking_signature: 'sig', tool_calls: [{ id: 't' }],
      tool_id: 't', metadata: { model: 'test-model' },
    });
  });

  it('apiClearSession POSTs to /clear', async () => {
    const { fn, calls } = mock();
    await apiClearSession('http://x', 's1', fn);
    const c = calls()[0];
    expect(c.url).toBe('http://x/api/sessions/s1/clear');
    expect(c.init.method).toBe('POST');
  });

  it('apiForkSession makes one atomic request and returns the persisted branch', async () => {
    const { fn, calls } = mock();
    const branch = { id: 'fork1', title: 'Fork', model_id: 'm', provider_name: 'p', created_at: '2026-01-01T00:00:00Z', messages: [] };
    fn.mockResolvedValue({ ok: true, status: 201, json: async () => branch } as Response);
    const res = await apiForkSession('http://x', 'source', 'm2', fn);
    expect(res).toEqual(branch);
    expect(calls()).toHaveLength(1);
    expect(calls()[0].url).toBe('http://x/api/sessions/source/fork');
    expect(JSON.parse(String(calls()[0].init.body))).toEqual({ through_id: 'm2' });
  });

  it('apiForkSession surfaces HTTP errors instead of returning a partial result', async () => {
    const { fn } = mock();
    fn.mockResolvedValue({ ok: false, status: 503, json: async () => ({ error: 'database locked' }) } as Response);
    await expect(apiForkSession('http://x', 'source', undefined, fn)).rejects.toThrow('database locked');
  });
});

describe('sliceThrough (fork branch point)', () => {
  const msgs = [
    { id: 'm1' },
    { id: 'm2' },
    { id: 'm3' },
  ];

  it('keeps the whole list when no branch point is given', () => {
    expect(sliceThrough(msgs)).toEqual(msgs);
  });

  it('keeps everything up to and including the branch point', () => {
    expect(sliceThrough(msgs, 'm2')).toEqual([{ id: 'm1' }, { id: 'm2' }]);
  });

  it('branching at the first message keeps exactly that message', () => {
    expect(sliceThrough(msgs, 'm1')).toEqual([{ id: 'm1' }]);
  });

  it('returns null for a message that is no longer in the list', () => {
    expect(sliceThrough(msgs, 'gone')).toBeNull();
    expect(sliceThrough([], 'm1')).toBeNull();
  });

  it('the fork request carries the branch point, not the whole client transcript', async () => {
    const { fn, calls } = mock();
    const prefix = sliceThrough(
      [
        { id: 'm1', role: 'user', content: 'one' },
        { id: 'm2', role: 'assistant', content: 'two' },
        { id: 'm3', role: 'user', content: 'three' },
      ],
      'm2',
    );
    fn.mockResolvedValue({ ok: true, status: 201, json: async () => ({ id: 'fork1', messages: prefix }) } as Response);
    await apiForkSession('http://x', 'source', 'm2', fn);
    expect(calls()).toHaveLength(1);
    expect(JSON.parse(String(calls()[0].init.body))).toEqual({ through_id: 'm2' });
  });
});