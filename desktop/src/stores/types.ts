// Shared application state contracts. Kept separate from the store implementation
// so UI and library modules can import types without loading Zustand or persistence.

export interface Model {
  id: string;
  // model_id is the bare vendor id the provider actually accepts. For a
  // built-in model it usually equals id; for a hand-added model id is the
  // composite "provider/model" key while model_id stays bare.
  model_id?: string;
  name: string;
  provider: string;
  plan: string;
  plans?: Array<{
    name: string;
    type?: string;
    description?: string;
    inputPrice?: number;
    outputPrice?: number;
    cachePrice?: number;
  }>;
  contextWindow?: number;
  maxOutputTokens?: number;
  // Per-model generation overrides. Absent = not configured, so the engine
  // falls back to the global defaults (see /api/models).
  temperature?: number;
  top_p?: number;
  // custom marks user-added models (created via 添加自定义模型), which also
  // means their provider is a user-defined vendor.
  custom?: boolean;
  capabilities?: {
    tools?: boolean;
    streaming?: boolean;
    jsonMode?: boolean;
  };
  supportsVision?: boolean;
  freeTier?: boolean;
  description?: string;
  updatedAt?: number;
  icon?: string;
  category?: string;
  tags?: string[];
  apiBase?: string;
  deprecated?: boolean;
  deprecatedCount?: number;
}

export interface RefreshSummary {
  totalAdded: number;
  totalRemoved: number;
  providers: Array<{
    name: string;
    added: number;
    removed: number;
    addedModels: Array<{ id: string; name: string }>;
    removedModels: string[];
  }>;
}

export interface Attachment {
  type?: string;       // "image" | "pdf" | ...
  mime?: string;       // image/png, image/jpeg, ...
  data?: string;       // base64-encoded content (no data: prefix)
  url?: string;        // optional external URL
  alt_text?: string;   // optional description
}

export interface Message {
  id: string;
  role: 'user' | 'assistant' | 'system';
  content: string;
  timestamp: number;
  attachments?: Attachment[];
  tool_calls?: unknown[];
  tool_id?: string;
  metadata?: {
    token_count?: number;
    cache_hit?: boolean;
    model?: string;
    finish_reason?: string;
  };
  thinking?: string;
  thinking_signature?: string;
  // Files touched by file-modifying tools in this assistant turn
  // (write_file / edit / search_replace). Set once the turn settles —
  // drives the inline review bar (diff + rewind) under the message.
  changedFiles?: string[];
}

export interface Session {
  id: string;
  title: string;
  messages: Message[];
  modelId: string;
  provider: string;
  createdAt: number;
  updatedAt?: number;
}

export interface Workspace {
  id: string;
  name: string;
  path: string;
  session_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface AppStore {
  // Language
  language: string;
  setLanguage: (lang: string) => void;

  // Security level (privacy boundary)
  securityLevel: string;
  setSecurityLevel: (level: string) => void;
  loadSecurityLevel: () => Promise<void>;

  // Permission mode (plan / agent / auto / yolo) — shared across components
  mode: string;
  setMode: (mode: string) => Promise<void>;
  fetchMode: () => Promise<void>;

  // Backend connection status
  backendUrl: string | null;
  backendConnected: boolean;
  backendChecking: boolean;
  backendVersion: string;
  setBackendUrl: (url: string | null) => void;
  checkBackend: () => Promise<void>;

  // Desktop settings (launch-on-login + fixed backend port + deep thinking)
  autostart: boolean;
  serverPort: number;
  thinkingTokens: number;
  setAutostart: (enabled: boolean) => void;
  setServerPort: (port: number) => void;
  setThinkingTokens: (tokens: number) => void;
  loadDesktopSettings: () => Promise<void>;

  // Models
  models: Model[];
  selectedModel: string;
  setModels: (models: Model[]) => void;
  setSelectedModel: (id: string) => void;
  refreshModels: () => Promise<void>;
  refreshSummary: RefreshSummary | null;
  clearRefreshSummary: () => void;

  // Sessions
  sessions: Session[];
  activeSessionId: string | null;
  // Open tabs (multi-session) — kept in the store (not ChatPage local state)
  // so they survive route changes and restarts.
  openTabIds: string[];
  // Visual order of tabs (independent of openTabIds). Persisted to localStorage.
  // When null (pre-migration), openTabIds is used as the display order.
  tabOrder: string[] | null;
  // Trash holds soft-deleted sessions (recoverable via restoreSession).
  trash: Session[];
  // Sessions with a live in-flight stream (multi-session parallel streaming).
  // Keyed by session id; drives per-tab spinners and guards the lazy message
  // fetch in setActiveSession from clobbering a still-streaming transcript.
  streamingSessions: Record<string, boolean>;
  setStreaming: (sessionId: string, on: boolean) => void;
  // Session roaming: attach the active surface to a turn that ANOTHER surface
  // (second window / VS Code / phone) is currently driving — probe via
  // /api/sessions/{id}/attach, then tail /api/events for live output.
  attachRoaming: (id: string) => void;
  createSession: (modelId: string, provider: string) => string;
  setActiveSession: (id: string) => void;
  deleteSession: (id: string) => void;
  closeTab: (id: string) => void;
  renameSession: (id: string, title: string) => void;
  loadSessions: (opts?: { keepActive?: boolean }) => Promise<void>;
  loadTrash: () => Promise<void>;
  restoreSession: (id: string) => Promise<void>;
  deleteForever: (id: string) => Promise<void>;
  purgeTrash: () => Promise<void>;
  // Drag-drop tab reordering
  reorderTab: (dragId: string, dropId: string) => void;

  // D1 split view: the session pinned to the right pane (null = single view).
  // Not persisted — sessions may not exist after a restart.
  splitSessionId: string | null;
  setSplitSession: (id: string | null) => void;

  // Workspaces (project containers grouping sessions)
  workspaces: Workspace[];
  activeWorkspaceId: string | null;
  loadWorkspaces: () => Promise<void>;
  createWorkspace: (name: string, path: string) => Promise<void>;
  updateWorkspace: (id: string, patch: { name?: string; path?: string }) => Promise<void>;
  setActiveWorkspace: (id: string) => void;

  // Messages
  addMessage: (sessionId: string, msg: Message) => void;
  updateMessage: (sessionId: string, msg: Message) => void;
  clearMessages: (sessionId: string) => void;

  // Token stats
  tokenUsage: { input: number; output: number; cacheHit: number; cost: string; saved: number };
  updateTokenUsage: (usage: Partial<AppStore['tokenUsage']>) => void;

  // Custom models (user-added providers)
  customModels: Model[];
  addCustomModel: (model: Model) => Promise<string | null>;
  removeCustomModel: (modelId: string, provider: string) => Promise<string | null>;
  loadCustomModels: () => Promise<void>;
  // Custom providers (vendors): PUT creates/updates an OpenAI-compatible
  // vendor, DELETE removes it together with its custom models.
  saveProvider: (name: string, apiBase: string, apiKey: string, timeoutSec: number) => Promise<string | null>;
  deleteProvider: (name: string) => Promise<string | null>;
}
