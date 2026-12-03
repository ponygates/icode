// localStorage fallback for the session list and tab layout. Message bodies are
// deliberately excluded: the backend database owns the transcript.

import type { Session } from './types';

export const LS_KEY = 'icode.sessions';
export const LS_TABS = 'icode.openTabIds';
export const LS_TAB_ORDER = 'icode.tabOrder';
export const LS_ACTIVE = 'icode.activeSessionId';
export const LS_WORKSPACE = 'icode.activeWorkspaceId';

export function saveToLocal(sessions: Session[]) {
  // Persist ONLY session metadata (id/title/model/provider/createdAt) — never
  // the full message transcript. Serializing up to 50 sessions of complete
  // chats on the critical path (every session mutation AND every streaming
  // frame) is what made the desktop "freeze" — see v0.25. The transcript is
  // owned by the backend DB; localStorage is just an offline fallback for the
  // session LIST, so message bodies must not live here.
  try {
    const meta = sessions.slice(-50).map((s) => ({
      id: s.id,
      title: s.title,
      modelId: s.modelId,
      provider: s.provider,
      createdAt: s.createdAt,
    }));
    localStorage.setItem(LS_KEY, JSON.stringify(meta));
  } catch {}
}

export function loadFromLocal(): Session[] {
  try {
    const raw = localStorage.getItem(LS_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw) as Array<Partial<Session>>;
    // Restore the messages field so the Session[] type stays valid; the
    // transcript is reloaded from the backend when a session is opened.
    return parsed.map((s) => ({ ...s, messages: [] } as Session));
  } catch {
    return [];
  }
}

export function loadOpenTabs(): string[] {
  try {
    const raw = localStorage.getItem(LS_TABS);
    const arr = raw ? JSON.parse(raw) : [];
    return Array.isArray(arr) ? arr : [];
  } catch {
    return [];
  }
}

export function loadTabOrder(): string[] | null {
  try {
    const raw = localStorage.getItem(LS_TAB_ORDER);
    const arr = raw ? JSON.parse(raw) : null;
    return Array.isArray(arr) ? arr : null;
  } catch {
    return null;
  }
}

export function loadActiveWorkspace(): string | null {
  try {
    const raw = localStorage.getItem(LS_WORKSPACE);
    return raw ? raw : null;
  } catch {
    return null;
  }
}

