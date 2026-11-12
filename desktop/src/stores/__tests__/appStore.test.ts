import { describe, it, expect, beforeEach, vi } from 'vitest';
import { useAppStore, type Model, type Session } from '../appStore';

function resetStore() {
  useAppStore.setState({
    language: 'zh-CN',
    securityLevel: 'local',
    mode: 'auto',
    backendUrl: null,
    backendConnected: false,
    backendChecking: false,
    autostart: false,
    serverPort: 0,
    models: [],
    selectedModel: 'openrouter/free',
    sessions: [],
    activeSessionId: null,
    openTabIds: [],
    workspaces: [],
    activeWorkspaceId: null,
    tokenUsage: { input: 0, output: 0, cacheHit: 0, cost: '', saved: 0 },
    customModels: [],
    refreshSummary: null,
  } as Partial<ReturnType<typeof useAppStore.getState>>);
}

describe('appStore', () => {
  beforeEach(() => {
    resetStore();
  });

  it('has sane defaults', () => {
    const s = useAppStore.getState();
    expect(s.language).toBe('zh-CN');
    expect(s.securityLevel).toBe('local');
    expect(s.mode).toBe('auto');
    expect(s.selectedModel).toBe('openrouter/free');
    expect(s.sessions).toEqual([]);
    expect(s.models).toEqual([]);
  });

  it('setModels / setSelectedModel update state', () => {
    const model: Model = { id: 'm1', name: 'M1', provider: 'p1', plan: 'free' };
    useAppStore.getState().setModels([model]);
    useAppStore.getState().setSelectedModel('m1');
    const s = useAppStore.getState();
    expect(s.models).toEqual([model]);
    expect(s.selectedModel).toBe('m1');
  });

  it('setSelectedModel with a new model id propagates', () => {
    useAppStore.getState().setSelectedModel('deepseek-v4-flash');
    expect(useAppStore.getState().selectedModel).toBe('deepseek-v4-flash');
  });

  it('setLanguage updates state and persists to localStorage', () => {
    useAppStore.getState().setLanguage('en');
    expect(useAppStore.getState().language).toBe('en');
    expect(localStorage.getItem('icode.language')).toBe('en');
  });

  it('setSecurityLevel updates state and persists to localStorage', () => {
    useAppStore.getState().setSecurityLevel('local');
    expect(useAppStore.getState().securityLevel).toBe('local');
    expect(localStorage.getItem('icode.securityLevel')).toBe('local');
  });

  it('setBackendUrl updates connection target', () => {
    useAppStore.getState().setBackendUrl('http://127.0.0.1:57356');
    expect(useAppStore.getState().backendUrl).toBe('http://127.0.0.1:57356');
  });

  it('setAutostart / setServerPort update desktop settings without a backend', () => {
    // backendUrl is null in tests, so these must not throw (fetch is skipped).
    useAppStore.getState().setAutostart(true);
    useAppStore.getState().setServerPort(57356);
    const s = useAppStore.getState();
    expect(s.autostart).toBe(true);
    expect(s.serverPort).toBe(57356);
  });

  it('createSession appends a session, activates it and opens a tab', () => {
    useAppStore.getState().createSession('deepseek-v4-flash', 'deepseek');
    const s = useAppStore.getState();
    expect(s.sessions).toHaveLength(1);
    expect(s.activeSessionId).toBe(s.sessions[0].id);
    expect(s.openTabIds).toEqual([s.sessions[0].id]);
    expect(s.sessions[0].modelId).toBe('deepseek-v4-flash');
    expect(s.sessions[0].provider).toBe('deepseek');
  });

  it('createSession generates unique ids and increments titles', () => {
    useAppStore.getState().createSession('a', 'p');
    useAppStore.getState().createSession('b', 'q');
    const s = useAppStore.getState();
    expect(s.sessions).toHaveLength(2);
    expect(s.sessions[0].id).not.toBe(s.sessions[1].id);
    expect(s.sessions[1].title).toBe('Session 2');
  });

  it('deleteSession removes the session and closes its tab', () => {
    useAppStore.getState().createSession('a', 'p');
    useAppStore.getState().createSession('b', 'q');
    const s0 = useAppStore.getState();
    const firstId = s0.sessions[0].id;
    const secondId = s0.sessions[1].id;
    useAppStore.getState().deleteSession(firstId);
    const s = useAppStore.getState();
    expect(s.sessions.map((x) => x.id)).toEqual([secondId]);
    expect(s.openTabIds).not.toContain(firstId);
  });

  it('renameSession updates the title in place', () => {
    useAppStore.getState().createSession('a', 'p');
    const id = useAppStore.getState().sessions[0].id;
    useAppStore.getState().renameSession(id, 'My renamed chat');
    expect(useAppStore.getState().sessions[0].title).toBe('My renamed chat');
  });

  it('addMessage / clearMessages manage the transcript', () => {
    useAppStore.getState().createSession('a', 'p');
    const id = useAppStore.getState().sessions[0].id;
    const msg = { id: 'm1', role: 'user', content: 'hi' } as Session['messages'][number];
    useAppStore.getState().addMessage(id, msg);
    expect(useAppStore.getState().sessions[0].messages).toEqual([msg]);
    useAppStore.getState().clearMessages(id);
    expect(useAppStore.getState().sessions[0].messages).toEqual([]);
  });

  it('updateTokenUsage merges partial usage', () => {
    useAppStore.getState().updateTokenUsage({ input: 100, output: 50 });
    const s = useAppStore.getState();
    expect(s.tokenUsage.input).toBe(100);
    expect(s.tokenUsage.output).toBe(50);
    useAppStore.getState().updateTokenUsage({ input: 150 });
    expect(useAppStore.getState().tokenUsage.input).toBe(150);
    expect(useAppStore.getState().tokenUsage.output).toBe(50);
  });

  it('addCustomModel / removeCustomModel call the backend', async () => {
    const calls: Array<{ method: string; url: string }> = [];
    (globalThis as any).fetch = async (url: string, opts?: RequestInit) => {
      calls.push({ method: opts?.method || 'GET', url: String(url) });
      const okBody = JSON.stringify({ ok: true });
      const modelsBody = JSON.stringify({ models: [] });
      return {
        ok: true,
        status: 200,
        json: async () => (String(url).includes('/api/config/model') && opts?.method === 'GET' ? modelsBody : okBody),
      } as Response;
    };
    try {
      useAppStore.setState({ backendUrl: 'http://localhost:PORT' });
      const model: Model = { id: 'custom-x', name: 'Custom X', provider: 'self', plan: 'own' };
      const addErr = await useAppStore.getState().addCustomModel(model);
      expect(addErr).toBeNull();
      expect(calls).toContainEqual({ method: 'PUT', url: 'http://localhost:PORT/api/config/model' });
      const rmErr = await useAppStore.getState().removeCustomModel('custom-x', 'self');
      expect(rmErr).toBeNull();
      expect(calls).toContainEqual({ method: 'DELETE', url: `http://localhost:PORT/api/config/model?id=${encodeURIComponent('self/custom-x')}` });
    } finally {
      delete (globalThis as any).fetch;
      useAppStore.setState({ backendUrl: null });
    }
  });
});

// ── session roaming (attachRoaming) ──

describe('appStore.attachRoaming', () => {
  let sidCounter = 0;
  const uniqueId = () => `roam-test-${Date.now().toString(36)}-${sidCounter++}`;

  /** SSE frames for a live turn: text → system → text → done. */
  function roamingSSE(sessionId: string): ReadableStream<Uint8Array> {
    const frames = [
      `data: ${JSON.stringify({ session_id: sessionId, event: { type: 'text', content: '你好，' } })}\n\n`,
      `data: ${JSON.stringify({ session_id: sessionId, event: { type: 'text', content: '正在漫游。' } })}\n\n`,
      `data: ${JSON.stringify({ session_id: sessionId, event: { type: 'system', content: '⚠️ 主模型不可用，已切换备用模型' } })}\n\n`,
      `data: ${JSON.stringify({ session_id: sessionId, event: { type: 'done' } })}\n\n`,
    ];
    const enc = new TextEncoder();
    let i = 0;
    return new ReadableStream({
      pull(ctrl) {
        if (i >= frames.length) { ctrl.close(); return; }
        ctrl.enqueue(enc.encode(frames[i++]));
      },
    });
  }

  function stubRoamingFetch(sessionId: string, streaming: boolean, calls: string[]): () => void {
    const realFetch = globalThis.fetch;
    (globalThis as any).fetch = async (input: RequestInfo | URL, opts?: RequestInit) => {
      const url = String(input);
      calls.push(url);
      if (url.endsWith(`/api/sessions/${sessionId}/attach`)) {
        return new Response(JSON.stringify({ session_id: sessionId, streaming }), { status: 200 });
      }
      if (url.includes('/api/events')) {
        return new Response(roamingSSE(sessionId), {
          status: 200,
          headers: { 'Content-Type': 'text/event-stream' },
        });
      }
      return new Response('{}', { status: 200 });
    };
    return () => { (globalThis as any).fetch = realFetch; };
  }

  it('attaches to a streaming session and renders the roaming transcript', async () => {
    const sid = uniqueId();
    const calls: string[] = [];
    // Controlled SSE stream: frames are pushed stage by stage so the test can
    // observe the mid-stream states (streaming flag, partial transcript)
    // before `done` settles the turn.
    const enc = new TextEncoder();
    let sseCtrl!: ReadableStreamDefaultController<Uint8Array>;
    const sse = new ReadableStream<Uint8Array>({ start: (c) => { sseCtrl = c; } });
    const pushEvent = (event: unknown) =>
      sseCtrl.enqueue(enc.encode(`data: ${JSON.stringify({ session_id: sid, event })}\n\n`));
    const realFetch = globalThis.fetch;
    (globalThis as any).fetch = async (input: RequestInfo | URL, opts?: RequestInit) => {
      const url = String(input);
      calls.push(url);
      if (url.endsWith(`/api/sessions/${sid}/attach`)) {
        return new Response(JSON.stringify({ session_id: sid, streaming: true }), { status: 200 });
      }
      if (url.includes('/api/events')) {
        return new Response(sse, { status: 200, headers: { 'Content-Type': 'text/event-stream' } });
      }
      return new Response('{}', { status: 200 });
    };
    try {
      useAppStore.setState({ backendUrl: 'http://localhost:PORT' });
      // attachRoaming writes into the session's transcript — make sure a
      // session with this id exists (addMessage silently ignores unknown ids).
      useAppStore.getState().createSession('m', 'p');
      useAppStore.setState((st) => ({
        activeSessionId: sid,
        sessions: st.sessions.map((s, i) => (i === st.sessions.length - 1 ? { ...s, id: sid } : s)),
      }));
      useAppStore.getState().attachRoaming(sid);

      // Stage 1: attach probe → streaming flag on.
      await vi.waitFor(() => {
        expect(useAppStore.getState().streamingSessions[sid]).toBe(true);
      }, { timeout: 2000 });

      // Stage 2: roaming text streams into the transcript placeholder.
      pushEvent({ type: 'text', content: '你好，' });
      pushEvent({ type: 'text', content: '正在漫游。' });
      await vi.waitFor(() => {
        const s = useAppStore.getState().sessions.find((x) => x.id === sid);
        const a = s?.messages.find((m) => m.role === 'assistant' && m.content.includes('正在漫游'));
        expect(a).toBeTruthy();
      }, { timeout: 2000 });

      // Stage 3: a system notice lands as its own message.
      pushEvent({ type: 'system', content: '⚠️ 主模型不可用，已切换备用模型' });
      await vi.waitFor(() => {
        const s = useAppStore.getState().sessions.find((x) => x.id === sid);
        expect(s?.messages.some((m) => m.role === 'system' && m.content.includes('备用模型'))).toBe(true);
      }, { timeout: 2000 });

      // Stage 4: done settles the turn and clears the streaming flag.
      pushEvent({ type: 'done' });
      sseCtrl.close();
      await vi.waitFor(() => {
        expect(useAppStore.getState().streamingSessions[sid]).toBeUndefined();
      }, { timeout: 2000 });
      const session = useAppStore.getState().sessions.find((s) => s.id === sid)!;
      const assistant = session.messages.find((m) => m.role === 'assistant' && m.content.includes('正在漫游'));
      expect(assistant!.content).toBe('你好，正在漫游。');
      expect(calls.some((u) => u.includes('/api/events'))).toBe(true);
    } finally {
      (globalThis as any).fetch = realFetch;
      useAppStore.setState({ backendUrl: null });
    }
  }, 10_000);

  it('is a no-op for an idle (non-streaming) session', async () => {
    const sid = uniqueId();
    const calls: string[] = [];
    const restore = stubRoamingFetch(sid, false, calls);
    try {
      useAppStore.setState({ backendUrl: 'http://localhost:PORT' });
      useAppStore.getState().attachRoaming(sid);
      await new Promise((r) => setTimeout(r, 50));
      expect(calls.some((u) => u.includes('/api/events'))).toBe(false);
      expect(useAppStore.getState().streamingSessions[sid]).toBeUndefined();
    } finally {
      restore();
      useAppStore.setState({ backendUrl: null });
    }
  });

  it('does not stack a second feed for a session that is already roaming', async () => {
    const sid = uniqueId();
    const calls: string[] = [];
    const restore = stubRoamingFetch(sid, true, calls);
    try {
      useAppStore.setState({ backendUrl: 'http://localhost:PORT' });
      useAppStore.getState().attachRoaming(sid);
      useAppStore.getState().attachRoaming(sid);
      await new Promise((r) => setTimeout(r, 100));
      const eventCalls = calls.filter((u) => u.includes('/api/events'));
      expect(eventCalls.length).toBeLessThanOrEqual(1);
    } finally {
      restore();
      useAppStore.setState({ backendUrl: null });
    }
  });
});
