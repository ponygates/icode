import { create } from 'zustand';
import { subscribeWithSelector } from 'zustand/middleware';
import i18n from '../i18n';
import { isICodeHealth } from '../lib/backendDiscovery';
import { attachSession, openRoamingStream, type RoamingHandle } from '../lib/sessionRoaming';
import type {
  Model, RefreshSummary, Attachment, Message, Session, AppStore,
} from './types';
export type {
  Model, RefreshSummary, Attachment, Message, Session, Workspace, AppStore,
} from './types';
import {
  LS_TABS, LS_TAB_ORDER, LS_ACTIVE, LS_WORKSPACE,
  saveToLocal, loadFromLocal, loadOpenTabs, loadTabOrder, loadActiveWorkspace,
} from './persistence';

// Live roaming feeds keyed by session id (module-level: handles are closures,
// not serializable store state). One feed per session max — re-opening a
// roaming session reuses the existing tail instead of stacking a second one.
const roamingStreams = new Map<string, RoamingHandle>();

// fetchWithTimeout wraps fetch with an AbortController so a single call can
// never hang forever (which previously could leave the app stuck on the
// welcome screen when the backend was slow or unreachable).
async function fetchWithTimeout(url: string, opts: RequestInit = {}, ms = 8000): Promise<Response> {
  const ctrl = new AbortController();
  const id = setTimeout(() => ctrl.abort(), ms);
  try {
    return await fetch(url, { ...opts, signal: ctrl.signal });
  } finally {
    clearTimeout(id);
  }
}

// Loose shapes for backend API responses (the Go server is authoritative).
interface ApiMessage {
  id?: string;
  role?: string;
  content?: string;
  attachments?: Attachment[];
  timestamp?: string | number;
  tool_calls?: unknown[];
  tool_id?: string;
  metadata?: Message['metadata'];
  thinking?: string;
  thinking_signature?: string;
}

function mapApiMessage(m: ApiMessage): Message {
  return {
    id: m.id || Math.random().toString(36).slice(2),
    role: (m.role as Message['role']) || 'assistant',
    content: m.content || '',
    attachments: m.attachments || [],
    timestamp: m.timestamp ? new Date(m.timestamp).getTime() : Date.now(),
    tool_calls: m.tool_calls,
    tool_id: m.tool_id,
    metadata: m.metadata,
    thinking: m.thinking,
    thinking_signature: m.thinking_signature,
  };
}
interface ApiSession {
  id: string;
  title?: string;
  messages?: ApiMessage[];
  model_id?: string;
  provider_name?: string;
  created_at?: string | number;
  updated_at?: string | number;
  metadata?: Record<string, unknown>;
}
interface ApiModelRef { id: string; name?: string; }
interface ApiRefreshResult {
  name: string;
  added?: ApiModelRef[];
  removed?: string[];
}
interface ApiRefreshData { results?: ApiRefreshResult[]; }



const defaultModels: Model[] = [
  { id: 'deepseek-v4-flash', name: 'DeepSeek V4 Flash', provider: 'deepseek', plan: 'Coding Plan' },
  { id: 'deepseek-v4-pro', name: 'DeepSeek V4 Pro', provider: 'deepseek', plan: 'Reasoning Plan' },
  { id: 'glm-5', name: 'GLM-5', provider: 'zhipu', plan: 'Coding Plan' },
  { id: 'glm-4-flash', name: 'GLM-4 Flash', provider: 'zhipu', plan: 'Free Plan' },
  { id: 'kimi-k2.7-code', name: 'Kimi K2.7 Code', provider: 'kimi', plan: 'Coding Plan' },
  { id: 'kimi-k2.6', name: 'Kimi K2.6', provider: 'kimi', plan: 'Token Plan' },
  { id: 'doubao-seed-2.1-pro', name: '豆包 Seed 2.1 Pro', provider: 'volcengine', plan: 'Coding Plan' },
  { id: 'doubao-seed-2.1-turbo', name: '豆包 Seed 2.1 Turbo', provider: 'volcengine', plan: 'Token Plan' },
  { id: 'hunyuan-turbos', name: '混元 TurboS', provider: 'tencent', plan: 'Coding Plan (free)' },
  { id: 'hunyuan-t1', name: '混元 T1', provider: 'tencent', plan: 'Reasoning Plan' },
  { id: 'pangu-5.0-pro', name: '盘古 5.0 Pro', provider: 'huawei', plan: 'Coding Plan' },
  { id: 'pangu-5.0-code', name: '盘古 5.0 Code', provider: 'huawei', plan: 'Code Plan' },
  { id: 'scnet-code', name: 'SCNET Code Pro', provider: 'scnet', plan: 'tokenplan' },
  { id: 'MiniMax-m2.5', name: 'MiniMax M2.5', provider: 'scnet', plan: 'codingplan' },
  { id: 'scnet-deepseek-v4-flash', name: 'DeepSeek V4 Flash', provider: 'scnet', plan: 'tokenplan' },
  { id: 'scnet-deepseek-v4-pro', name: 'DeepSeek V4 Pro', provider: 'scnet', plan: 'tokenplan' },
  { id: 'auto', name: 'OpenRouter Auto', provider: 'openrouter', plan: 'Auto Router' },
  { id: 'openrouter/free', name: 'OpenRouter Free', provider: 'openrouter', plan: 'Free Tier' },
  { id: 'anthropic/claude-sonnet-4', name: 'Claude Sonnet 4', provider: 'openrouter', plan: 'Coding Plan' },
  { id: 'openai/gpt-4o', name: 'GPT-4o', provider: 'openrouter', plan: 'Token Plan' },
  { id: 'google/gemini-2.0-flash-exp:free', name: 'Gemini 2.0 Flash', provider: 'openrouter', plan: 'Free Tier' },
];

export const useAppStore = create<AppStore>()(
  subscribeWithSelector((set, get) => ({
  language: 'zh-CN',
  setLanguage: (lang) => {
    set({ language: lang });
    i18n.changeLanguage(lang);
    localStorage.setItem('icode.language', lang);
    // Sync the backend so the ENGINE follows too: /lang persists
    // cfg.Language and refreshes the system prompt, making model replies,
    // reasoning, and code comments match the UI locale.
    const url = get().backendUrl;
    if (url) {
      fetch(`${url}/api/slash`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ text: `/lang ${lang}`, session_id: get().activeSessionId || '' }),
      }).catch(() => {});
    }
  },

  // Security level — defaults to "local" (safest). iCode NEVER sends
  // telemetry or usage data anywhere, regardless of level.
  securityLevel: 'local',
  setSecurityLevel: (level) => {
    set({ securityLevel: level });
    localStorage.setItem('icode.securityLevel', level);
  },
  loadSecurityLevel: async () => {
    try {
      const res = await window.icode?.getSecurityLevel?.();
      if (res?.level) set({ securityLevel: res.level });
    } catch { /* ignore — keep default */ }
  },

  // Permission mode — synced bidirectionally with backend
  mode: 'auto',
  setMode: async (mode) => {
    set({ mode });
    const url = get().backendUrl;
    if (url) {
      try {
        await fetch(`${url}/api/config`, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ defaults: { mode } }),
        });
        // Also update the backend permission gate directly
        await fetch(`${url}/api/permission/mode`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ mode }),
        });
      } catch { /* retry on next toggle */ }
    }
  },
  fetchMode: async () => {
    const url = get().backendUrl;
    if (url) {
      try {
        const res = await fetch(`${url}/api/config`);
        if (res.ok) {
          const cfg = await res.json();
          if (cfg?.defaults?.mode) set({ mode: cfg.defaults.mode });
        }
      } catch {}
    }
  },

  // Backend connection status
  backendUrl: null,
  backendConnected: false,
  backendChecking: true,
  backendVersion: '',
  setBackendUrl: (url) => set({ backendUrl: url }),

  // Desktop settings — kept in sync with the backend config (/api/config).
  autostart: false,
  serverPort: 0,
  thinkingTokens: 0,
  setAutostart: (enabled) => {
    set({ autostart: enabled });
    const url = get().backendUrl;
    if (url) {
      fetch(`${url}/api/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ autostart: enabled }),
      }).catch(() => { /* retry on next toggle */ });
    }
  },
  setServerPort: (port) => {
    set({ serverPort: port });
    const url = get().backendUrl;
    if (url) {
      fetch(`${url}/api/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ server: { port } }),
      }).catch(() => { /* retry on next change */ });
    }
  },
  setThinkingTokens: (tokens) => {
    set({ thinkingTokens: tokens });
    const url = get().backendUrl;
    if (url) {
      fetch(`${url}/api/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ defaults: { thinking_tokens: tokens } }),
      }).catch(() => { /* retry on next change */ });
    }
  },
  loadDesktopSettings: async () => {
    const url = get().backendUrl;
    if (!url) return;
    try {
      const res = await fetch(`${url}/api/config`);
      if (res.ok) {
        const cfg = await res.json();
        if (typeof cfg?.autostart === 'boolean') set({ autostart: cfg.autostart });
        if (typeof cfg?.server?.port === 'number') set({ serverPort: cfg.server.port });
        if (typeof cfg?.defaults?.thinking_tokens === 'number') set({ thinkingTokens: cfg.defaults.thinking_tokens });
      }
    } catch { /* keep defaults */ }
  },

  checkBackend: async () => {
    set({ backendChecking: true });
    try {
      // Strategy 1: Electron IPC discovery (window.icode injected by preload)
      if (window.icode && window.icode.getBackendURL) {
        const url = await window.icode.getBackendURL();
        if (url) {
          set({ backendUrl: url });
          const res = await fetchWithTimeout(`${url}/api/health`, { method: 'GET', cache: 'no-cache' });
          if (res.ok) {
            const health = await res.json().catch(() => null);
            // A 200 alone is not proof the URL points at iCode — any server
            // can answer with an HTML page; verify the health payload.
            if (isICodeHealth(health)) {
              set({ backendConnected: true, backendChecking: false, backendVersion: health.version || '' });
              return;
            }
          }
        }
      }

      // Strategy 2: Relative URL discovery (frontend served by Go backend)
      const origin = window.location.origin;
      if (origin && origin !== 'null' && !origin.startsWith('file://')) {
        try {
          const relRes = await fetchWithTimeout(`${origin}/api/health`, { method: 'GET', cache: 'no-cache' });
          if (relRes.ok) {
            const health = await relRes.json().catch(() => null);
            // Same guard as strategy 1: a dev server's SPA index answering
            // 200 here must not be mistaken for the backend.
            if (isICodeHealth(health)) {
              set({ backendUrl: origin, backendConnected: true, backendChecking: false, backendVersion: health.version || '' });
              return;
            }
          }
        } catch { /* not served by same origin */ }
      }

      // Strategy 3: Try localhost discovery (common dev scenario)
      for (const port of [57356, 8080, 3000]) {
        try {
          const lr = await fetchWithTimeout(`http://127.0.0.1:${port}/api/health`, { method: 'GET', cache: 'no-cache' });
          if (lr.ok) {
            const health = await lr.json().catch(() => null);
            if (isICodeHealth(health)) {
              set({ backendUrl: `http://127.0.0.1:${port}`, backendConnected: true, backendChecking: false, backendVersion: health.version || '' });
              return;
            }
          }
        } catch { /* try next port */ }
      }

      set({ backendConnected: false, backendChecking: false });
    } catch {
      set({ backendConnected: false, backendChecking: false });
    }
  },

  models: defaultModels,
  selectedModel: 'openrouter/free',
  setModels: (models) => set({ models }),
  setSelectedModel: (id) => set({ selectedModel: id }),
  refreshSummary: null,
  clearRefreshSummary: () => set({ refreshSummary: null }),

  async refreshModels() {
    // Try Electron IPC
    if (window.icode && window.icode.listModels) {
      const models = await window.icode.listModels();
      if (Array.isArray(models) && models.length > 0) {
        set({ models });
        return;
      }
    }
    // HTTP fallback (native WebView2 desktop)
    const { backendUrl } = get();
    if (backendUrl) {
      let refreshData: ApiRefreshData | null = null;
      try {
        const resp = await fetch(`${backendUrl}/api/models/refresh`, { method: 'POST' });
        if (resp.ok) {
          refreshData = await resp.json();
        }
      } catch { /* ignore — refresh is optional, list still works */ }
      try {
        const res = await fetch(`${backendUrl}/api/models`, { cache: 'no-cache' });
        if (res.ok) {
          const data = await res.json();
          const list = data.models || data || [];
          if (Array.isArray(list) && list.length > 0) {
            set({ models: list });
          }
        }
      } catch { /* ignore */ }

      if (refreshData && refreshData.results) {
        const summary: RefreshSummary = { totalAdded: 0, totalRemoved: 0, providers: [] };
        for (const r of refreshData.results) {
          const added = r.added || [];
          const removed = r.removed || [];
          if (added.length > 0 || removed.length > 0) {
            summary.providers.push({
              name: r.name,
              added: added.length,
              removed: removed.length,
              addedModels: added.map((m) => ({ id: m.id, name: m.name || m.id })),
              removedModels: removed,
            });
            summary.totalAdded += added.length;
            summary.totalRemoved += removed.length;
          }
        }
        if (summary.totalAdded > 0 || summary.totalRemoved > 0) {
          set({ refreshSummary: summary });
        }
      }
    }
    // Also check backend health
    get().checkBackend();
    // Keep the user-added custom models in sync with the backend config.
    await get().loadCustomModels();
  },

  sessions: [],
  activeSessionId: null,
  openTabIds: loadOpenTabs(),
  tabOrder: loadTabOrder(),
  trash: [],
  streamingSessions: {},
  splitSessionId: null,

  setSplitSession: (id) => set({ splitSessionId: id }),

  setStreaming: (sessionId, on) => {
    set((state) => {
      // New object identity only when the membership actually changes —
      // TabBar subscribes to this slice and must not re-render per event.
      if (!!state.streamingSessions[sessionId] === on) return state;
      const next = { ...state.streamingSessions };
      if (on) next[sessionId] = true;
      else delete next[sessionId];
      return { streamingSessions: next };
    });
  },

  attachRoaming: (id) => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    // Already tailing this session, or a LOCAL stream owns it (this window
    // initiated the turn — its own feed renders it; a second tail would
    // double every event).
    if (roamingStreams.has(id) || get().streamingSessions[id]) return;
    void (async () => {
      const info = await attachSession(backendUrl, id);
      // The probe may lose a race against the turn finishing — either way a
      // non-streaming session needs no tail (history fetch already covers it).
      if (!info?.streaming) return;
      if (roamingStreams.has(id) || get().streamingSessions[id]) return;
      get().setStreaming(id, true);
      // Roaming transcript placeholder: the same rendering path as a local
      // assistant message, filled by throttled text flushes.
      const msgId = `roam-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`;
      const ts = Date.now();
      get().addMessage(id, { id: msgId, role: 'assistant', content: '', timestamp: ts });
      let buf = '';
      let flushTimer: ReturnType<typeof setTimeout> | null = null;
      const flush = () => {
        if (flushTimer != null) { clearTimeout(flushTimer); flushTimer = null; }
        get().updateMessage(id, { id: msgId, role: 'assistant', content: buf, timestamp: ts });
      };
      const finish = () => {
        flush();
        get().setStreaming(id, false);
        handle.close();
        roamingStreams.delete(id);
      };
      const handle = openRoamingStream(backendUrl, id, (ev) => {
        switch (ev?.type) {
          case 'text':
            // Throttled coalescing: roaming text arrives per-token and a
            // store write per event would re-render the transcript hundreds
            // of times per second.
            buf += (ev as { content?: string }).content || '';
            if (flushTimer == null) {
              flushTimer = setTimeout(() => {
                flushTimer = null;
                get().updateMessage(id, { id: msgId, role: 'assistant', content: buf, timestamp: ts });
              }, 60);
            }
            break;
          case 'system':
            get().addMessage(id, {
              id: `sys-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`,
              role: 'system',
              content: (ev as { content?: string }).content || '',
              timestamp: Date.now(),
            });
            break;
          case 'error':
            buf += `\n\n⚠ ${(ev as { content?: string }).content || ''}`;
            finish();
            break;
          case 'done':
            finish();
            break;
          default:
            break; // tool_use / thinking / permission: full roaming parity is a later slice
        }
      });
      roamingStreams.set(id, handle);
    })();
  },

  workspaces: [],
  activeWorkspaceId: loadActiveWorkspace(),

  loadSessions: async (opts?: { keepActive?: boolean }) => {
    // keepActive (focus refresh): sync CLI-side writes into the list WITHOUT
    // yanking the user away from the session they are reading. The default
    // (startup) keeps the "resume the most recently used session" behavior.
    const resumeLoaded = (loaded: Session[]) => {
      if (loaded.length === 0) return;
      const keepActive = !!opts?.keepActive;
      const cur = get().activeSessionId;
      if (keepActive && cur && loaded.some((s) => s.id === cur)) {
        loadActive(cur);
        return;
      }
      set({ activeSessionId: loaded[0].id });
      loadActive(loaded[0].id);
    };
    // Lazily load one session's messages (the list API returns metadata only,
    // so opening a session / restoring the last active one needs a follow-up
    // GET /api/sessions/{id}). Without this, history would render blank.
    // Soft-deleted sessions must never surface: the HTTP path already filters
    // via ?trash, but the Electron IPC bridge (window.icode.listSessions) may
    // return the full list, so the metadata.deleted marker is honoured here as
    // a defensive fallback for every source.
    const mapSession = (s: ApiSession): Session | null => {
      if (s.metadata && s.metadata.deleted === true) return null;
      return {
        id: s.id,
        title: s.title || '会话',
        messages: (s.messages || []).map((m) => ({
          id: m.id || Math.random().toString(36).slice(2),
          role: (m.role as Message['role']) || 'assistant',
          content: m.content || '',
          attachments: m.attachments || [],
          timestamp: m.timestamp ? new Date(m.timestamp).getTime() : Date.now(),
        })),
        modelId: s.model_id || 'openrouter/free',
        provider: s.provider_name || 'openrouter',
        createdAt: s.created_at ? new Date(s.created_at).getTime() : Date.now(),
        updatedAt: s.updated_at ? new Date(s.updated_at).getTime() : undefined,
      };
    };
    const loadActive = (aid: string) => {
      const { backendUrl } = get();
      if (!backendUrl) return;
      fetch(`${backendUrl}/api/sessions/${aid}`, { cache: 'no-cache' })
        .then((r) => (r.ok ? r.json() : null))
        .then((data: ApiSession | null) => {
          if (!data) return;
          // Never clobber a session that is still streaming (parallel tabs).
          if (get().streamingSessions[aid]) return;
          const msgs = (data.messages || []).map(mapApiMessage);
          set((state) => ({
            sessions: state.sessions.map((s) => (s.id === aid ? { ...s, messages: msgs } : s)),
          }));
        })
        .catch(() => {});
    };
    try {
      // Try Electron IPC first
      if (window.icode && window.icode.listSessions) {
        const list = await window.icode.listSessions();
        if (Array.isArray(list) && list.length > 0) {
          const loaded: Session[] = (list as ApiSession[])
            .map(mapSession)
            .filter((s): s is Session => s !== null);
          set((state) => ({
            sessions: loaded,
            openTabIds: state.openTabIds.length > 0 ? state.openTabIds : loaded.map((s) => s.id),
          }));
          saveToLocal(loaded);
          resumeLoaded(loaded);
          return;
        }
      }

      // HTTP fallback (native WebView2 desktop)
      const { backendUrl } = get();
      if (backendUrl) {
        const res = await fetch(`${backendUrl}/api/sessions`, { cache: 'no-cache' });
        if (res.ok) {
          const data = await res.json();
          const list = data.sessions || data || [];
          if (Array.isArray(list) && list.length > 0) {
            const loaded: Session[] = (list as ApiSession[])
              .map(mapSession)
              .filter((s): s is Session => s !== null);
            set({ sessions: loaded });
            saveToLocal(loaded);
            resumeLoaded(loaded);
            return;
          }
        }
      }

      // Final fallback — always try localStorage, regardless of IPC/HTTP state
      const local = loadFromLocal();
      if (local.length > 0) {
        set((state) => ({
          sessions: local,
          openTabIds: state.openTabIds.length > 0 ? state.openTabIds : local.map((s) => s.id),
          activeSessionId: local[0].id,
        }));
        loadActive(local[0].id);
      }
    } catch { /* ignore */ }
  },

  createSession: (modelId, provider) => {
    const session: Session = {
      id: Date.now().toString(36) + Math.random().toString(36).slice(2, 7),
      title: `Session ${get().sessions.length + 1}`,
      messages: [],
      modelId,
      provider,
      createdAt: Date.now(),
    };

    const { backendUrl, activeWorkspaceId } = get();

    // Deep binding: if a workspace is active, append the new session to it
    // (fire-and-forget — state update below is synchronous).
    if (activeWorkspaceId && backendUrl) {
      const wsId = activeWorkspaceId;
      fetch(`${backendUrl}/api/workspaces/${wsId}/sessions`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ session_id: session.id }),
      }).catch(() => {});
    }

    // Persist to backend (fire-and-forget — don't block state update)
    if (window.icode && window.icode.createSession) {
      window.icode.createSession({
        id: session.id,
        title: session.title,
        model_id: modelId,
        provider_name: provider,
        created_at: new Date(session.createdAt).toISOString(),
      }).catch(() => {});
    } else if (backendUrl) {
      fetch(`${backendUrl}/api/sessions`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          id: session.id,
          title: session.title,
          model_id: modelId,
          provider_name: provider,
          created_at: new Date(session.createdAt).toISOString(),
        }),
      }).catch(() => {});
    }
    set((state) => ({
      sessions: [...state.sessions, session],
      activeSessionId: session.id,
      openTabIds: state.openTabIds.includes(session.id)
        ? state.openTabIds
        : [...state.openTabIds, session.id],
      // Optimistic workspace membership update so the sidebar count reflects
      // the new session immediately (backend is the source of truth).
      workspaces: activeWorkspaceId
        ? state.workspaces.map((w) =>
            w.id === activeWorkspaceId && !w.session_ids.includes(session.id)
              ? { ...w, session_ids: [...w.session_ids, session.id] }
              : w
          )
        : state.workspaces,
    }));
    return session.id;
  },

  setActiveSession: (id) => {
    set((state) => ({
      activeSessionId: id,
      openTabIds: state.openTabIds.includes(id)
        ? state.openTabIds
        : [...state.openTabIds, id],
    }));
    // The sessions list no longer carries message bodies (backend returns
    // metadata only to avoid freezing on startup), so load this session's
    // messages lazily the moment it becomes active.
    const { backendUrl } = get();
    if (backendUrl) {
      fetch(`${backendUrl}/api/sessions/${id}`, { cache: 'no-cache' })
        .then((r) => (r.ok ? r.json() : null))
        .then((data: ApiSession | null) => {
          if (!data) return;
          // Never clobber a session that is still streaming (parallel tabs).
          if (get().streamingSessions[id]) return;
          const msgs = (data.messages || []).map(mapApiMessage);
          set((state) => ({
            sessions: state.sessions.map((s) => (s.id === id ? { ...s, messages: msgs } : s)),
          }));
        })
        .catch(() => {});
    }
    // Session roaming: if ANOTHER surface (second window / VS Code / phone)
    // is currently driving this session, attach to its live turn so the
    // transcript streams here too. No-op when the session is idle.
    get().attachRoaming(id);
  },

  renameSession: (id, title) => {
    const clean = (title || '').trim();
    // Update local state immediately for responsive UI.
    set((state) => ({
      sessions: state.sessions.map((s) =>
        s.id === id ? { ...s, title: clean || s.title } : s
      ),
    }));
    if (!clean) return;
    const { backendUrl } = get();
    if (backendUrl) {
      fetch(`${backendUrl}/api/sessions/${id}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ title: clean }),
      }).catch(() => {});
    }
  },

  deleteSession: (id) => {
    // Soft delete: the transcript is archived + hidden (recoverable from the
    // sidebar trash section via restoreSession). Debounce rapid re-clicks so
    // a fast double-click does not fire two writes.
    const now = Date.now();
    if (now - (deleteDebounce.get(id) || 0) < 500) return;
    deleteDebounce.set(id, now);
    set((state) => {
      const remaining = state.sessions.filter((s) => s.id !== id);
      // If we just deleted the active session, switch to the most recent one.
      let nextId = state.activeSessionId;
      if (nextId === id) {
        nextId = remaining.length > 0 ? remaining[remaining.length - 1].id : null;
      }
      return {
        sessions: remaining,
        activeSessionId: nextId,
        openTabIds: state.openTabIds.filter((t) => t !== id),
      };
    });
    // Soft-delete on backend, then refresh the trash list.
    const { backendUrl } = get();
    if (backendUrl) {
      fetch(`${backendUrl}/api/sessions/trash`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ session_id: id }),
      }).then(() => { get().loadTrash(); }).catch(() => {});
    }
  },

  loadTrash: async () => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    try {
      const res = await fetch(`${backendUrl}/api/sessions?trash=1`, { cache: 'no-cache' });
      if (!res.ok) return;
      const data = await res.json();
      const list = data.sessions || data || [];
      if (!Array.isArray(list)) return;
      const loaded: Session[] = list.map((s: ApiSession) => ({
        id: s.id,
        title: s.title || '会话',
        messages: [],
        modelId: s.model_id || 'openrouter/free',
        provider: s.provider_name || 'openrouter',
        createdAt: s.created_at ? new Date(s.created_at).getTime() : Date.now(),
      }));
      set({ trash: loaded });
    } catch { /* ignore */ }
  },

  restoreSession: async (id) => {
    const { backendUrl } = get();
    if (backendUrl) {
      try {
        await fetch(`${backendUrl}/api/sessions/restore`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ session_id: id }),
        });
      } catch { /* ignore */ }
    }
    set((state) => ({ trash: state.trash.filter((s) => s.id !== id) }));
    await get().loadSessions();
  },

  deleteForever: async (id) => {
    const { backendUrl } = get();
    if (backendUrl) {
      try {
        await fetch(`${backendUrl}/api/sessions/${id}`, { method: 'DELETE' });
      } catch { /* ignore */ }
    }
    set((state) => ({ trash: state.trash.filter((s) => s.id !== id) }));
  },

  purgeTrash: async () => {
    const { backendUrl } = get();
    if (backendUrl) {
      try {
        await fetch(`${backendUrl}/api/sessions/trash/purge`, { method: 'POST' });
      } catch { /* ignore */ }
    }
    set({ trash: [] });
  },

  // closeTab removes a session from the open-tab strip WITHOUT deleting it.
  // If the last open tab is closed, a fresh session is spawned (which is
  // auto-bound to the active workspace), so the strip always has ≥1 entry.
  closeTab: (id) => {
    const state = get();
    const remaining = state.openTabIds.filter((t) => t !== id);
    if (remaining.length === 0) {
      const active = state.sessions.find((s) => s.id === state.activeSessionId);
      state.createSession(active?.modelId || state.selectedModel, active?.provider || 'openrouter');
      return;
    }
    const nextOrder = state.tabOrder
      ? state.tabOrder.filter((t) => t !== id)
      : null;
    set({ openTabIds: remaining, tabOrder: nextOrder });
    if (state.activeSessionId === id) {
      set({ activeSessionId: remaining[remaining.length - 1] });
    }
  },

  // Drag-drop reordering: moves `dragId` to the position where `dropId`
  // currently sits, preserving all other entries' relative order.
  reorderTab: (dragId, dropId) => {
    const state = get();
    const current = state.tabOrder ?? state.openTabIds;
    if (!current.includes(dragId) || !current.includes(dropId)) return;
    const fromIdx = current.indexOf(dragId);
    const toIdx = current.indexOf(dropId);
    if (fromIdx === toIdx) return;
    const next = [...current];
    const [moved] = next.splice(fromIdx, 1);
    next.splice(toIdx, 0, moved);
    set({ tabOrder: next });
  },

  // ── Workspaces ──
  loadWorkspaces: async () => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    try {
      const res = await fetch(`${backendUrl}/api/workspaces`, { cache: 'no-cache' });
      if (res.ok) {
        const data = await res.json();
        set({ workspaces: data.workspaces || [] });
      }
    } catch { /* ignore */ }
  },

  createWorkspace: async (name, path) => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    try {
      const res = await fetch(`${backendUrl}/api/workspaces`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name, path }),
      });
      if (res.ok) {
        await get().loadWorkspaces();
      }
    } catch { /* ignore */ }
  },

  setActiveWorkspace: (id) => {
    set({ activeWorkspaceId: id });
    const ws = get().workspaces.find((w) => w.id === id);
    // Bind the backend working directory to the workspace path so bash /
    // file tools act on the chosen folder (三端 cwd 打通). The /cd command
    // routes through the shared slash layer and persists the change.
    if (ws?.path) {
      const url = get().backendUrl;
      if (url) {
        fetch(`${url}/api/slash`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ text: '/cd ' + ws.path, session_id: get().activeSessionId || '' }),
        }).catch(() => { /* ignore — workspace switch still proceeds */ });
      }
    }
    // When switching into a workspace that already holds sessions, jump to
    // its most recent one (deep session↔workspace binding).
    if (ws && ws.session_ids.length > 0) {
      const last = ws.session_ids[ws.session_ids.length - 1];
      set((state) => ({
        activeSessionId: last,
        openTabIds: state.openTabIds.includes(last)
          ? state.openTabIds
          : [...state.openTabIds, last],
      }));
    }
    // Empty workspace: keep the current session so the user can start one
    // (createSession will auto-bind it to this workspace).
  },

  updateWorkspace: async (id, patch) => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    try {
      const res = await fetch(`${backendUrl}/api/workspaces/${id}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      if (res.ok) {
        await get().loadWorkspaces();
      }
    } catch { /* ignore */ }
  },

  addMessage: (sessionId, msg) => {
    set((state) => ({
      sessions: state.sessions.map((s) =>
        s.id === sessionId
          ? { ...s, messages: [...s.messages, msg] }
          : s
      ),
    }));
  },

  updateMessage: (sessionId, updated) => {
    set((state) => ({
      sessions: state.sessions.map((s) =>
        s.id === sessionId
          ? {
              ...s,
              messages: s.messages.map((m) =>
                m.id === updated.id ? updated : m
              ),
            }
          : s
      ),
    }));
  },

  clearMessages: (sessionId) => {
    set((state) => ({
      sessions: state.sessions.map((s) =>
        s.id === sessionId ? { ...s, messages: [] } : s
      ),
    }));
  },

  tokenUsage: { input: 0, output: 0, cacheHit: 0, cost: '', saved: 0 },
  updateTokenUsage: (usage) => {
    set((state) => ({
      tokenUsage: { ...state.tokenUsage, ...usage },
    }));
  },

  // Custom models (user-added providers). The backend config file is the
  // source of truth: adding/removing goes through PUT/DELETE /api/config/model
  // so the model is persisted server-side and registered in the engine — a
  // localStorage-only write (the old behaviour) never reached chat time.
  customModels: [],
  addCustomModel: async (model) => {
    const { backendUrl } = get();
    if (!backendUrl) return 'Backend not connected';
    try {
      const res = await fetchWithTimeout(`${backendUrl}/api/config/model`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          provider: model.provider,
          model_id: model.id,
          name: model.name,
          base_url: model.apiBase || '',
          // Optional metadata. The backend feeds these into ModelInfo, which is
          // what the context gauge and the max-tokens ceiling are derived from —
          // leaving them out makes a hand-added model look like it has an
          // unknown window.
          context_window: model.contextWindow || 0,
          max_output_tokens: model.maxOutputTokens || 0,
          custom: true,
        }),
      });
      if (!res.ok) {
        // The server answers with an actionable message ("this vendor already
        // ships that model", "model_id must not contain whitespace"); showing
        // only the status code would hide the reason.
        const detail = await res.json().catch(() => null);
        return (detail && detail.error) || `HTTP ${res.status}`;
      }
      await get().loadCustomModels();
      await get().refreshModels();
      return null;
    } catch (e) {
      return String(e);
    }
  },
  removeCustomModel: async (modelId, provider) => {
    const { backendUrl } = get();
    if (!backendUrl) return 'Backend not connected';
    // Callers come in two shapes: the bare vendor id plus its provider, or an
    // already-composite id as returned by /api/config/models ("provider/model").
    // Prefixing blindly produced "provider/provider/model", which 404s — so
    // deletions from the custom-models list silently never worked.
    const canonical = !provider || modelId.startsWith(`${provider}/`)
      ? modelId
      : `${provider}/${modelId}`;
    try {
      const res = await fetchWithTimeout(
        `${backendUrl}/api/config/model?id=${encodeURIComponent(canonical)}`,
        { method: 'DELETE' }
      );
      if (!res.ok) {
        const detail = await res.json().catch(() => null);
        return (detail && detail.error) || `HTTP ${res.status}`;
      }
      await get().loadCustomModels();
      await get().refreshModels();
      return null;
    } catch (e) {
      return String(e);
    }
  },
  loadCustomModels: async () => {
    const { backendUrl } = get();
    if (!backendUrl) return;
    try {
      const res = await fetchWithTimeout(`${backendUrl}/api/config/models`, { cache: 'no-cache' });
      if (res.ok) {
        const data = await res.json();
        const list = data.models || [];
        const mapped: Model[] = list
          .filter((m: any) => m && m.custom)
          .map((m: any) => ({
            id: m.model_id || m.id,
            name: m.name || m.model_id,
            provider: m.provider,
            plan: 'Custom',
            apiBase: m.base_url || undefined,
          }));
        set({ customModels: mapped });
      }
    } catch { /* ignore — backend may be down; keep previous state */ }
  },
  saveProvider: async (name, apiBase, apiKey, timeoutSec) => {
    const { backendUrl } = get();
    if (!backendUrl) return 'Backend not connected';
    try {
      const res = await fetchWithTimeout(`${backendUrl}/api/config/provider`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name,
          api_base: apiBase || '',
          api_key: apiKey || '',
          timeout_sec: timeoutSec || 0,
        }),
      });
      if (!res.ok) {
        const data = await res.json().catch(() => ({}));
        const msg = (data as any)?.error;
        return msg ? `HTTP ${res.status}: ${msg}` : `HTTP ${res.status}`;
      }
      await get().refreshModels();
      return null;
    } catch (e) {
      return String(e);
    }
  },
  deleteProvider: async (name) => {
    const { backendUrl } = get();
    if (!backendUrl) return 'Backend not connected';
    try {
      const res = await fetchWithTimeout(
        `${backendUrl}/api/config/provider?name=${encodeURIComponent(name)}`,
        { method: 'DELETE' }
      );
      if (!res.ok) return `HTTP ${res.status}`;
      await get().refreshModels();
      return null;
    } catch (e) {
      return String(e);
    }
  },
})));

// ── Persistence (localStorage fallback) ──
// Debounced + selector-scoped so it NEVER blocks the UI thread. The previous
// implementation subscribed to EVERY state change and ran a synchronous
// JSON.stringify of up to 50 full sessions on each one — that serialization on
// the critical path (every startup action AND every streaming frame) is what
// made the desktop "freeze" at launch and while generating.
let persistTimer: ReturnType<typeof setTimeout> | null = null;

// deleteDebounce guards against rapid re-clicks of the same session's delete
// button firing redundant optimistic updates + DELETE round-trips.
const deleteDebounce = new Map<string, number>();

function flushPersist() {
  if (persistTimer != null) {
    clearTimeout(persistTimer);
    persistTimer = null;
  }
  const state = useAppStore.getState();
  saveToLocal(state.sessions || []);
  try {
    localStorage.setItem(LS_TABS, JSON.stringify(state.openTabIds || []));
    localStorage.setItem(LS_TAB_ORDER, JSON.stringify(state.tabOrder ?? null));
    if (state.activeSessionId) localStorage.setItem(LS_ACTIVE, state.activeSessionId);
    if (state.activeWorkspaceId) localStorage.setItem(LS_WORKSPACE, state.activeWorkspaceId);
  } catch { /* quota / serialization error — ignore */ }
}

function schedulePersist() {
  if (persistTimer != null) return;
  persistTimer = setTimeout(flushPersist, 800);
}

// Only persist when the actually-persisted slices change (not on backend
// connection state, models, token usage, etc.).
useAppStore.subscribe(
  (s) => [s.sessions, s.openTabIds, s.tabOrder, s.activeSessionId, s.activeWorkspaceId] as const,
  () => schedulePersist(),
  {
    equalityFn: (a, b) =>
      a[0] === b[0] && a[1] === b[1] && a[2] === b[2] && a[3] === b[3] && a[4] === b[4],
  }
);

// Flush any pending write on real exit (tray "退出" terminates the process).
if (typeof window !== 'undefined') {
  window.addEventListener('beforeunload', flushPersist);
}

// ── localStorage persistence (fallback when backend is unavailable) ──
