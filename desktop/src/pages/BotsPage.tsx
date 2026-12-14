import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import { useAppStore } from '../stores/appStore';
import { ArrowLeft, Bot, CheckCircle2, Crown, Loader2, MessageSquare, Play, RefreshCw, RotateCcw, Send, Sparkles, Square, Radio, ShieldCheck, Star, UserMinus, UserPlus } from 'lucide-react';

// Desktop iBot squad view (M2 + M3 resident runtime): resident bots from the
// engine's BotManager. Four zones: the approval queue (tools a bot is blocked
// on until the user decides), the squad cards (identity/status/rounds/schedule/
// budget/branch/last output + direct message), the bus history (collaboration
// timeline), and the wake broadcast bar. Polling is 2s — collaboration is live,
// and GET /api/bots returns compact snapshots plus a bounded history tail.

interface BotStatus {
  name: string;
  identity: string;
  status: 'idle' | 'working' | 'stopped';
  last_output: string;
  last_wake: string;
  tokens_total: number;
  rounds: number;
  // M3 常驻运行时字段；旧后端不返回时按缺省处理（undefined → 不展示）。
  schedule?: string;
  next_wake?: string;
  session?: string;
  work_dir?: string;
  branch?: string;
  pending?: number;
  questions?: number;
  tokens_today?: number;
  daily_budget?: number;
  current?: string;
  queued?: number;
  model?: string;
}

// One resident turn. Activity is the QBot-style live step list (tool calls,
// approval waits), while output is the final answer for that wake-up.
interface BotTurn {
  id: string;
  from: string;
  type: string;
  input: string;
  output?: string;
  activity?: string[];
  status: 'running' | 'done' | 'error' | 'interrupted' | 'budget';
  tokens?: number;
  started: string;
  ended?: string;
}

// 等待用户裁决的工具调用；id 用于 POST /api/bots/approve。
interface BotPending {
  id: string;
  bot: string;
  tool: string;
  command?: string;
  prompt: string;
  severity?: string;
  created_at: string;
}

// 主 bot 最近一次实质汇报（tell 链路的终点）；按 id 去重只展示最新。
interface BotReport {
  id: string;
  bot: string;
  text: string;
  time: string;
}

type Decision = 'allow' | 'allow_all' | 'deny';

// bot 挂起等待用户拍板的多选题（问答卡）；id 用于 POST /api/bots/answer。
interface BotQuestion {
  id: string;
  bot: string;
  question: string;
  options: string[];
  created_at: string;
}

interface BotMessage {
  from: string;
  to: string;
  type: 'user' | 'task' | 'result';
  content: string;
  time: string;
}

const statusColor: Record<BotStatus['status'], string> = {
  working: 'var(--accent, #4f6ef7)',
  idle: '#4caf50',
  stopped: 'var(--text-muted)',
};

/** 零值时间（Go 的 time.Time{}）与已过去的时刻都算「已到期」。 */
const wakeIsDue = (iso?: string): boolean => {
  if (!iso) return false;
  const ms = Date.parse(iso);
  return !Number.isFinite(ms) || ms <= Date.now() || new Date(ms).getUTCFullYear() < 1970;
};

const fmtClock = (iso: string): string => {
  const ms = Date.parse(iso);
  return Number.isFinite(ms) ? new Date(ms).toLocaleString() : iso;
};

/** 大数压缩成 12.3k / 1.2M，避免卡片行被七位数撑开。 */
export function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(n);
}

// 每张卡片的输入框是独立 state；集中在父组件避免卡片重挂丢失草稿。
export default function BotsPage(): React.ReactElement {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const backendUrl = useAppStore((s) => s.backendUrl);
  const [bots, setBots] = useState<BotStatus[]>([]);
  const [history, setHistory] = useState<BotMessage[]>([]);
  const [dropped, setDropped] = useState(0);
  const [pending, setPending] = useState<BotPending[]>([]);
  const [questions, setQuestions] = useState<BotQuestion[]>([]);
  // 主 bot 最近汇报（GET /api/bots 的 report 字段）；按 id 去重展示。
  const [report, setReport] = useState<BotReport | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [wakeDraft, setWakeDraft] = useState('');
  // 单群模型：主 bot（leader）接 /tell 派活并汇报；旧后端不返回 leader 字段时为 ''。
  const [leader, setLeader] = useState('');
  const [tellDraft, setTellDraft] = useState('');
  const [addDraft, setAddDraft] = useState('');
  // AI 帮建：一句话描述 → POST /api/bots/create（LLM 生成定义并入群）。
  // 生成动辄几十秒：独立 creating 态 + 独立 fetch，不占共享 busy——
  // busy 会把整页按钮都锁住，锻造期间其他操作不该被冻结。
  const [createDraft, setCreateDraft] = useState('');
  const [creating, setCreating] = useState(false);
  const [createdName, setCreatedName] = useState<string | null>(null);
  const [createError, setCreateError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [openChats, setOpenChats] = useState<Set<string>>(new Set());
  const [transcripts, setTranscripts] = useState<Record<string, BotTurn[]>>({});
  const inFlight = useRef(false);
  // One transcript request per bot at a time: the 1.5s chat poll can outlive
  // its interval on a slow backend, and two overlapping responses can land in
  // either order — showing an older turn list after a newer one.
  const transcriptInFlight = useRef<Set<string>>(new Set());
  // Last-seen status per bot. A working→idle transition between polls means
  // "that round finished" — the cue for the in-page done toast. Empty on the
  // first poll so a page open never fires a toast for an already-idle bot.
  const prevStatuses = useRef<Record<string, string>>({});
  const [doneToast, setDoneToast] = useState('');
  // t goes through a ref so load's identity depends only on backendUrl — a
  // t in the deps would rebuild load every render (test mocks mint a fresh t
  // per render) and the poll effect would re-register in an infinite loop.
  const tRef = useRef(t);
  tRef.current = t;

  const load = useCallback(async () => {
    if (!backendUrl || inFlight.current) return;
    inFlight.current = true;
    try {
      const r = await fetch(`${backendUrl}/api/bots`);
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      const d = await r.json();
      setBots((d.bots || []) as BotStatus[]);
      setHistory((d.history || []) as BotMessage[]);
      setDropped(d.dropped || 0);
      setPending((d.pending || []) as BotPending[]);
      setQuestions((d.questions || []) as BotQuestion[]);
      setReport((d.report as BotReport) || null);
      setLeader((d.leader as string) || '');
      // working→idle = 本轮跑完；合并成一条提示（多个 bot 同时完成只弹一次）。
      const next: Record<string, string> = {};
      const finished: string[] = [];
      for (const b of (d.bots || []) as BotStatus[]) {
        next[b.name] = b.status;
        if (prevStatuses.current[b.name] === 'working' && b.status === 'idle') {
          finished.push(b.name);
        }
      }
      if (finished.length > 0) {
        setDoneToast(tRef.current('bots.doneToast', { names: finished.map((n) => `@${n}`).join('、') }));
      }
      prevStatuses.current = next;
      setLoadError(null);
    } catch (e) {
      // Keep the previous snapshot, but do NOT stay silent: a backend that
      // never comes up used to look exactly like an empty squad, so the user
      // had no way to tell "no bots" from "the app is broken".
      setLoadError(e instanceof Error ? e.message : String(e));
    }
    inFlight.current = false;
    setLoaded(true);
  }, [backendUrl]);

  // The done toast dismisses itself after 8s (and a newer toast replaces it).
  useEffect(() => {
    if (!doneToast) return;
    const timer = window.setTimeout(() => setDoneToast(''), 8000);
    return () => window.clearTimeout(timer);
  }, [doneToast]);

  // Poll the squad snapshot every 2s, but skip ticks while the window is
  // hidden (minimised / another tab) — nobody is looking at the panel, and
  // the poll is the page's only background traffic. Coming back triggers an
  // immediate refresh so the panel is never stale on return.
  useEffect(() => {
    void load();
    const tick = () => { if (!document.hidden) void load(); };
    const timer = window.setInterval(tick, 2000);
    document.addEventListener('visibilitychange', tick);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', tick);
    };
  }, [load]);

  const loadTranscript = useCallback(async (name: string) => {
    if (!backendUrl || transcriptInFlight.current.has(name)) return;
    transcriptInFlight.current.add(name);
    try {
      const r = await fetch(`${backendUrl}/api/bots/${encodeURIComponent(name)}/transcript`);
      if (r.ok) {
        const d = await r.json();
        setTranscripts((prev) => ({ ...prev, [name]: (d.turns || []) as BotTurn[] }));
      }
    } catch {
      // Keep the last loaded transcript while the server is briefly away.
    } finally {
      transcriptInFlight.current.delete(name);
    }
  }, [backendUrl]);

  // Refresh an open chat view faster than the squad snapshot so tool steps
  // and the final answer appear while the bot is still working.
  useEffect(() => {
    if (openChats.size === 0) return;
    const tick = () => {
      if (document.hidden) return;
      openChats.forEach((name) => { void loadTranscript(name); });
    };
    tick();
    const timer = window.setInterval(tick, 1500);
    document.addEventListener('visibilitychange', tick);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener('visibilitychange', tick);
    };
  }, [openChats, loadTranscript]);

  // POST helpers — authFetch injects the Bearer token on same-origin calls.
  const post = async (path: string, body: unknown): Promise<boolean> => {
    if (!backendUrl || busy) return false;
    setBusy(true);
    try {
      const r = await fetch(`${backendUrl}${path}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      });
      return r.ok;
    } catch {
      return false;
    } finally {
      setBusy(false);
    }
  };

  const sendMessage = async (name: string) => {
    const content = (drafts[name] || '').trim();
    if (!content) return;
    if (await post(`/api/bots/${encodeURIComponent(name)}/message`, { content })) {
      setDrafts((prev) => ({ ...prev, [name]: '' }));
      load(); // immediately reflect the new inbox state
    }
  };

  const wake = async () => {
    const prompt = wakeDraft.trim();
    if (!prompt) return;
    if (await post('/api/bots/wake', { prompt })) {
      setWakeDraft('');
      load();
    }
  };

  // 微信群式"找群主"：任务只交给主 bot，由它分解、分派同伴并汇报。
  const tellLeader = async () => {
    const message = tellDraft.trim();
    if (!message) return;
    if (await post('/api/bots/tell', { message })) {
      setTellDraft('');
      load();
    }
  };

  // 换主：把某个 bot 设为主 bot（/tell 与汇报都归它）。
  const makeLeader = async (name: string) => {
    if (await post('/api/bots/leader', { name })) load();
  };

  // 入群：bot 名或 .md 定义文件路径（移出过的名字会重新启用）。
  const addBot = async () => {
    const source = addDraft.trim();
    if (!source) return;
    if (await post('/api/bots/add', { source })) {
      setAddDraft('');
      load();
    }
  };

  // AI 帮建：主模型把一句话描述写成 bot 定义文件并入群（对标 X Custom
  // Groks）。响应可能要几十秒——按钮转圈但页面其他部分照常可用。
  const createBot = async () => {
    const description = createDraft.trim();
    if (!description || creating || !backendUrl) return;
    setCreating(true);
    setCreatedName(null);
    setCreateError(null);
    try {
      const r = await fetch(`${backendUrl}/api/bots/create`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ description }),
      });
      const d = await r.json().catch(() => ({} as Record<string, unknown>));
      if (!r.ok || !d.ok) {
        setCreateError(typeof d.error === 'string' ? d.error : `HTTP ${r.status}`);
        return;
      }
      setCreateDraft('');
      setCreatedName(String(d.bot || ''));
      load(); // 新成员立即上卡片
    } catch (e) {
      setCreateError(e instanceof Error ? e.message : String(e));
    } finally {
      setCreating(false);
    }
  };

  // 移群：把 bot 移出群。定义文件保留，之后可重新入群。
  const removeBot = async (name: string) => {
    if (!window.confirm(t('bots.removeConfirm', { name }))) return;
    if (await post(`/api/bots/${encodeURIComponent(name)}/remove`, {})) load();
  };

  const stopAll = async () => {
    if (await post('/api/bots/stop', {})) load();
  };

  // 重启小队：把已停止的 bot 拉起来（记忆、预算与 worktree 都保留）。
  const startAll = async () => {
    if (await post('/api/bots/start', {})) load();
  };

  // 裁决一条挂起的审批；决定作用于该 bot 的独立会话（ibot:<name>）。
  const resolve = async (id: string, decision: Decision) => {
    if (await post('/api/bots/approve', { id, decision })) load();
  };

  // 回答 bot 挂起的提问（问答卡）；index 是 0 基选项下标，和后端一致。
  const answer = async (id: string, index: number) => {
    if (await post('/api/bots/answer', { id, index })) load();
  };

  const interruptBot = async (name: string) => {
    if (await post(`/api/bots/${encodeURIComponent(name)}/interrupt`, {})) {
      load();
      if (openChats.has(name)) void loadTranscript(name);
    }
  };

  // New chat: clears cross-round memory. The backend refuses only while a round
  // is running (409), so a stopped bot can be reset too — otherwise a bot that
  // was stopped mid-conversation could never have its memory cleared without
  // restarting the whole squad.
  const resetBot = async (name: string) => {
    if (!window.confirm(t('bots.resetConfirm', { name }))) return;
    if (await post(`/api/bots/${encodeURIComponent(name)}/reset`, {})) {
      setTranscripts((prev) => ({ ...prev, [name]: [] }));
      load();
    }
  };

  // No fetch here on purpose: the openChats effect below loads the transcript
  // as soon as the set changes. Firing one from inside the state updater would
  // run twice under React StrictMode and race the poll.
  const toggleChat = (name: string) => {
    setOpenChats((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  };

  const anyStopped = bots.some((b) => b.status === 'stopped');

  const toggle = (name: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  };

  const working = bots.filter((b) => b.status === 'working').length;

  const cardStyle: React.CSSProperties = {
    background: 'var(--bg-primary)',
    borderRadius: 8,
    border: '1px solid var(--border-color)',
    padding: '12px 14px',
    marginBottom: 10,
  };

  const inputStyle: React.CSSProperties = {
    flex: 1,
    background: 'var(--bg-secondary, #171a21)',
    border: '1px solid var(--border-color)',
    borderRadius: 6,
    padding: '6px 10px',
    fontSize: 12,
    color: 'var(--text-primary)',
    outline: 'none',
  };

  return (
    <div style={{ maxWidth: 860, margin: '0 auto', padding: '32px 24px' }}>
      {/* Round-finished toast: a working→idle transition between polls means
          that bot finished its round. Floats top-right, auto-dismisses in 8s. */}
      {doneToast && (
        <div
          style={{
            position: 'fixed', top: 16, right: 16, zIndex: 1000,
            display: 'flex', alignItems: 'center', gap: 8,
            background: 'var(--bg-secondary)', border: '1px solid var(--accent, #4f6ef7)',
            borderRadius: 10, padding: '10px 14px', fontSize: 12,
            color: 'var(--text-primary)', boxShadow: '0 4px 16px rgba(0,0,0,.25)',
            cursor: 'pointer', maxWidth: '80vw',
          }}
          onClick={() => setDoneToast('')}
          role="status"
        >
          <CheckCircle2 size={14} color="var(--accent, #4f6ef7)" />
          {doneToast}
        </div>
      )}
      {/* Header */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginBottom: 8 }}>
        <button
          onClick={() => navigate('/')}
          className="interactive"
          title={t('shortcuts.close')}
          aria-label={t('shortcuts.close')}
          style={{ background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
        ><ArrowLeft size={18} /></button>
        <div style={{ flex: 1 }}>
          <div style={{ fontSize: 22, fontWeight: 700, color: 'var(--text-primary)', letterSpacing: '-0.02em' }}>
            {t('bots.title')}
          </div>
          <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 2 }}>
            {t('bots.desc')}
          </div>
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          {working > 0 && (
            <span style={{ fontSize: 12, color: 'var(--accent, #4f6ef7)', background: 'var(--bg-primary)', border: '1px solid var(--border-color)', borderRadius: 999, padding: '3px 10px' }}>
              {t('bots.workingCount', { count: working })}
            </span>
          )}
          {pending.length > 0 && (
            <span
              title={t('bots.pendingTitle')}
              style={{ fontSize: 12, fontWeight: 600, color: '#e6a23c', border: '1px solid #e6a23c66', background: '#e6a23c14', borderRadius: 999, padding: '3px 10px', display: 'flex', alignItems: 'center', gap: 4 }}
            >
              <ShieldCheck size={12} />
              {t('bots.pendingBadge', { count: pending.length })}
            </span>
          )}
          {questions.length > 0 && (
            <span
              title={t('bots.questionTitle')}
              style={{ fontSize: 12, fontWeight: 600, color: '#4f6ef7', border: '1px solid #4f6ef766', background: '#4f6ef714', borderRadius: 999, padding: '3px 10px', display: 'flex', alignItems: 'center', gap: 4 }}
            >
              <MessageSquare size={12} />
              {t('bots.questionBadge', { count: questions.length })}
            </span>
          )}
          {dropped > 0 && (
            <span title={t('bots.droppedHint')} style={{ fontSize: 12, color: '#e06c6c', border: '1px solid #e06c6c44', borderRadius: 999, padding: '3px 10px' }}>
              {t('bots.dropped', { count: dropped })}
            </span>
          )}
          {anyStopped && (
            <button
              onClick={startAll}
              disabled={busy}
              className="interactive"
              title={t('bots.startAll')}
              aria-label={t('bots.startAll')}
              style={{ background: 'none', border: '1px solid var(--border-color)', color: '#4caf50', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
            ><Play size={14} /></button>
          )}
          <button
            onClick={stopAll}
            disabled={busy}
            className="interactive"
            title={t('bots.stopAll')}
            aria-label={t('bots.stopAll')}
            style={{ background: 'none', border: '1px solid var(--border-color)', color: '#e06c6c', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
          ><Square size={14} /></button>
          <button
            onClick={load}
            className="interactive"
            title={t('bots.refresh')}
            aria-label={t('bots.refresh')}
            style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-muted)', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
          ><RefreshCw size={14} /></button>
        </div>
      </div>

      {/* Tell-the-leader bar — the primary "talk to the manager" entry */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, margin: '14px 0 8px' }}>
        <Crown size={14} color="var(--accent, #4f6ef7)" />
        <input
          value={tellDraft}
          onChange={(e) => setTellDraft(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter') tellLeader(); }}
          placeholder={leader ? t('bots.tellPlaceholder', { name: leader }) : t('bots.tellNoLeader')}
          style={inputStyle}
        />
        <button
          onClick={tellLeader}
          disabled={busy || !leader || !tellDraft.trim()}
          className="interactive"
          title={t('bots.tellTitle')}
          aria-label={t('bots.tellTitle')}
          style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--accent, #4f6ef7)', cursor: 'pointer', padding: '6px 12px', display: 'flex', alignItems: 'center', gap: 4, borderRadius: 6, fontSize: 12 }}
        ><Send size={12} />{t('bots.tell')}</button>
      </div>

      {/* Wake broadcast bar */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, margin: '0 0 8px' }}>
        <Radio size={14} color="var(--text-muted)" />
        <input
          value={wakeDraft}
          onChange={(e) => setWakeDraft(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter') wake(); }}
          placeholder={t('bots.wakePlaceholder')}
          style={inputStyle}
        />
        <button
          onClick={wake}
          disabled={busy || !wakeDraft.trim()}
          style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--accent, #4f6ef7)', cursor: 'pointer', padding: '6px 12px', display: 'flex', alignItems: 'center', gap: 4, borderRadius: 6, fontSize: 12 }}
        ><Send size={12} />{t('bots.wake')}</button>
      </div>

      {/* Squad membership — add a bot by name or .md path */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, margin: '0 0 18px' }}>
        <UserPlus size={14} color="var(--text-muted)" />
        <input
          value={addDraft}
          onChange={(e) => setAddDraft(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter') addBot(); }}
          placeholder={t('bots.addPlaceholder')}
          style={inputStyle}
        />
        <button
          onClick={addBot}
          disabled={busy || !addDraft.trim()}
          className="interactive"
          title={t('bots.addTitle')}
          aria-label={t('bots.addTitle')}
          style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-secondary, #aab)', cursor: 'pointer', padding: '6px 12px', display: 'flex', alignItems: 'center', gap: 4, borderRadius: 6, fontSize: 12 }}
        >{t('bots.add')}</button>
      </div>

      {/* AI-forged membership — describe the bot in one sentence, the main
          model writes the definition and it joins the group (X Custom Groks
          style). Long request: spinner while forging, page stays usable. */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, margin: '0 0 8px' }}>
        <Sparkles size={14} color="var(--text-muted)" />
        <input
          value={createDraft}
          onChange={(e) => setCreateDraft(e.target.value)}
          onKeyDown={(e) => { if (e.key === 'Enter') createBot(); }}
          placeholder={t('bots.createPlaceholder')}
          disabled={creating}
          style={inputStyle}
        />
        <button
          onClick={createBot}
          disabled={creating || !createDraft.trim()}
          className="interactive"
          title={t('bots.createTitle')}
          aria-label={t('bots.createTitle')}
          style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--accent, #4f6ef7)', cursor: 'pointer', padding: '6px 12px', display: 'flex', alignItems: 'center', gap: 4, borderRadius: 6, fontSize: 12, whiteSpace: 'nowrap' }}
        >
          {creating
            ? <Loader2 size={12} style={{ animation: 'spin 1s linear infinite' }} />
            : <Sparkles size={12} />}
          {creating ? t('bots.creating') : t('bots.create')}
        </button>
      </div>
      {createdName && (
        <div style={{ fontSize: 12, color: '#4caf50', margin: '0 0 8px' }}>
          {t('bots.created', { name: createdName })}
        </div>
      )}
      {createError && (
        <div role="alert" style={{ fontSize: 12, color: '#e06c6c', margin: '0 0 8px' }}>
          {t('bots.createFailed')} — {createError}
        </div>
      )}

      {/* Latest leader report — the end of the /tell pipeline. Rendered
          before the approval queue so a finished task summary is the first
          thing the returning user reads. */}
      {report && (
        <div style={{ ...cardStyle, borderColor: 'var(--accent, #4f6ef7)', borderLeft: '3px solid var(--accent, #4f6ef7)', display: 'flex', gap: 10, alignItems: 'flex-start', marginBottom: 16 }}>
          <Crown size={14} color="var(--accent, #4f6ef7)" style={{ marginTop: 2, flexShrink: 0 }} />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12 }}>
              <span style={{ fontWeight: 600, color: 'var(--text-primary)' }}>{t('bots.reportTitle', { name: report.bot })}</span>
              <span style={{ marginLeft: 'auto', fontSize: 11, color: 'var(--text-muted)' }}>{fmtClock(report.time)}</span>
            </div>
            <div
              style={{
                marginTop: 6, fontSize: 12, lineHeight: 1.6, color: 'var(--text-secondary, #aab)',
                whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: '10em', overflow: 'auto',
              }}
            >{report.text}</div>
          </div>
        </div>
      )}

      {/* Approval queue — bots stay parked on these until the user decides */}
      {pending.length > 0 && (
        <div style={{ marginBottom: 16 }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: '#e6a23c', marginBottom: 8 }}>
            {t('bots.pendingTitle')}
          </div>
          {pending.map((p) => {
            const action = p.command || p.prompt || '';
            return (
              <div
                key={p.id}
                style={{ ...cardStyle, borderColor: '#e6a23c66', marginBottom: 8 }}
              >
                <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12 }}>
                  <span style={{ fontFamily: 'monospace', fontWeight: 600, color: 'var(--text-primary)' }}>@{p.bot}</span>
                  <span style={{ fontFamily: 'monospace', color: 'var(--accent, #4f6ef7)' }}>{p.tool}</span>
                  {p.severity && p.severity !== 'low' && (
                    <span style={{ fontSize: 11, color: '#e06c6c', border: '1px solid #e06c6c44', borderRadius: 999, padding: '0 8px' }}>{p.severity}</span>
                  )}
                  <span style={{ marginLeft: 'auto', fontSize: 11, color: 'var(--text-muted)' }}>{fmtClock(p.created_at)}</span>
                </div>
                {action && (
                  <pre
                    style={{
                      padding: '8px 10px', margin: '8px 0 0', background: 'var(--bg-secondary, #171a21)', borderRadius: 6,
                      border: '1px solid var(--border-color)', fontSize: 11, lineHeight: 1.5, color: 'var(--text-secondary, #aab)',
                      whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: '6em', overflow: 'auto',
                    }}
                  >{action}</pre>
                )}
                <div style={{ display: 'flex', gap: 8, marginTop: 10 }}>
                  <button
                    onClick={() => resolve(p.id, 'allow')}
                    disabled={busy}
                    style={{ background: 'none', border: '1px solid #4caf5088', color: '#4caf50', cursor: 'pointer', padding: '4px 12px', borderRadius: 6, fontSize: 12 }}
                  >{t('bots.approve')}</button>
                  <button
                    onClick={() => resolve(p.id, 'allow_all')}
                    disabled={busy}
                    title={t('bots.always')}
                    style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-secondary, #aab)', cursor: 'pointer', padding: '4px 12px', borderRadius: 6, fontSize: 12 }}
                  >{t('bots.always')}</button>
                  <button
                    onClick={() => resolve(p.id, 'deny')}
                    disabled={busy}
                    style={{ background: 'none', border: '1px solid #e06c6c88', color: '#e06c6c', cursor: 'pointer', padding: '4px 12px', borderRadius: 6, fontSize: 12 }}
                  >{t('bots.deny')}</button>
                </div>
              </div>
            );
          })}
        </div>
      )}

      {/* Question cards — a bot parked on a decision only the user can make */}
      {questions.length > 0 && (
        <div style={{ marginBottom: 16 }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: '#4f6ef7', marginBottom: 8 }}>
            {t('bots.questionTitle')}
          </div>
          {questions.map((q) => (
            <div key={q.id} style={{ ...cardStyle, borderColor: '#4f6ef766', marginBottom: 8 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12 }}>
                <span style={{ fontFamily: 'monospace', fontWeight: 600, color: 'var(--text-primary)' }}>@{q.bot}</span>
                <span style={{ marginLeft: 'auto', fontSize: 11, color: 'var(--text-muted)' }}>{fmtClock(q.created_at)}</span>
              </div>
              <div
                style={{
                  marginTop: 8, fontSize: 13, lineHeight: 1.5, color: 'var(--text-primary)',
                  whiteSpace: 'pre-wrap', wordBreak: 'break-word',
                }}
              >{q.question}</div>
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: 8, marginTop: 10 }}>
                {(q.options || []).map((opt, i) => (
                  <button
                    key={`${q.id}-${i}`}
                    onClick={() => answer(q.id, i)}
                    disabled={busy}
                    style={{
                      background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-primary)',
                      cursor: 'pointer', padding: '4px 12px', borderRadius: 6, fontSize: 12, textAlign: 'left',
                    }}
                  >{i + 1}. {opt}</button>
                ))}
              </div>
            </div>
          ))}
        </div>
      )}

      {/* Backend unreachable — a silent catch used to make this look like an
          empty squad. Show the reason and a retry that doesn't wait 2s. */}
      {loadError && (
        <div
          role="alert"
          style={{ ...cardStyle, borderColor: '#e06c6c66', display: 'flex', alignItems: 'center', gap: 10, fontSize: 12 }}
        >
          <span style={{ color: '#e06c6c', fontWeight: 600 }}>{t('bots.loadFailed')}</span>
          <span style={{ color: 'var(--text-muted)', fontFamily: 'monospace', wordBreak: 'break-all' }}>{loadError}</span>
          <button
            onClick={load}
            className="interactive"
            style={{ marginLeft: 'auto', background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-primary)', cursor: 'pointer', padding: '4px 12px', borderRadius: 6, fontSize: 12 }}
          >{t('bots.retry')}</button>
        </div>
      )}

      {/* First poll still in flight — an empty list here would read as "no bots". */}
      {!loaded && !loadError && (
        <div style={{ marginTop: 48, textAlign: 'center', color: 'var(--text-muted)', fontSize: 13 }}>
          <Bot size={36} style={{ opacity: 0.4, marginBottom: 10 }} />
          <div>{t('bots.loading')}</div>
        </div>
      )}

      {/* Squad cards */}
      {loaded && bots.length === 0 && !loadError && (
        <div style={{ marginTop: 48, textAlign: 'center', color: 'var(--text-muted)', fontSize: 13 }}>
          <Bot size={36} style={{ opacity: 0.4, marginBottom: 10 }} />
          <div>{t('bots.empty')}</div>
        </div>
      )}
      {bots.map((b) => (
        <div key={b.name} style={cardStyle}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Bot size={14} color="var(--text-muted)" />
            {b.name === leader && (
              <span
                title={t('bots.leader')}
                style={{ display: 'flex', color: '#e6a23c', cursor: 'help' }}
              ><Star size={12} fill="#e6a23c" /></span>
            )}
            <span style={{ fontFamily: 'monospace', fontSize: 13, color: 'var(--text-primary)', fontWeight: 600 }}>@{b.name}</span>
            <span style={{ fontSize: 11, color: statusColor[b.status], border: `1px solid ${statusColor[b.status]}44`, borderRadius: 999, padding: '1px 8px' }}>
              {t(`bots.status.${b.status}`)}
            </span>
            <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.rounds', { count: b.rounds })}</span>
            {b.tokens_total > 0 && (
              <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.tokens', { count: b.tokens_total })}</span>
            )}
            {(b.queued || 0) > 0 && (
              <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.queued', { count: b.queued })}</span>
            )}
            {(b.pending || 0) > 0 && (
              <span style={{ fontSize: 11, fontWeight: 600, color: '#e6a23c' }}>
                {t('bots.waitingApproval')} · {b.pending}
              </span>
            )}
            {(b.questions || 0) > 0 && (
              <span style={{ fontSize: 11, fontWeight: 600, color: '#4f6ef7' }}>
                {t('bots.waitingQuestion')} · {b.questions}
              </span>
            )}
            <div style={{ marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 6 }}>
              {b.name !== leader && (
                <button
                  onClick={() => makeLeader(b.name)}
                  disabled={busy}
                  className="interactive"
                  title={t('bots.makeLeader')}
                  aria-label={t('bots.makeLeader')}
                  style={{ background: 'none', border: '1px solid var(--border-color)', color: '#e6a23c', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
                ><Crown size={12} /></button>
              )}
              {b.name !== leader && (
                <button
                  onClick={() => removeBot(b.name)}
                  disabled={busy}
                  className="interactive"
                  title={t('bots.remove')}
                  aria-label={t('bots.remove')}
                  style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-muted)', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
                ><UserMinus size={12} /></button>
              )}
              <button
                onClick={() => toggleChat(b.name)}
                className="interactive"
                title={t('bots.chat')}
                aria-label={t('bots.chat')}
                style={{ background: 'none', border: '1px solid var(--border-color)', color: openChats.has(b.name) ? 'var(--accent, #4f6ef7)' : 'var(--text-muted)', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
              ><MessageSquare size={12} /></button>
              {b.status === 'working' && (
                <button
                  onClick={() => interruptBot(b.name)}
                  disabled={busy}
                  className="interactive"
                  title={t('bots.interrupt')}
                  aria-label={t('bots.interrupt')}
                  style={{ background: 'none', border: '1px solid #e06c6c88', color: '#e06c6c', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
                ><Square size={12} /></button>
              )}
              {b.status !== 'working' && (
                <button
                  onClick={() => resetBot(b.name)}
                  disabled={busy}
                  className="interactive"
                  title={t('bots.reset')}
                  aria-label={t('bots.reset')}
                  style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-muted)', cursor: 'pointer', padding: 4, display: 'flex', borderRadius: 6 }}
                ><RotateCcw size={12} /></button>
              )}
            </div>
          </div>
          <div style={{ marginTop: 4, fontSize: 12, color: 'var(--text-secondary, #aab)' }}>{b.identity}</div>
          {b.status === 'working' && b.current && (
            <div style={{ marginTop: 4, fontSize: 11, color: 'var(--accent, #4f6ef7)', fontFamily: 'monospace', whiteSpace: 'nowrap', overflow: 'hidden', textOverflow: 'ellipsis' }}>
              {b.current}
            </div>
          )}
          {b.model && (
            <div style={{ marginTop: 2, fontSize: 10, color: 'var(--text-muted)', fontFamily: 'monospace' }}>{b.model}</div>
          )}
          {(b.schedule || b.daily_budget || b.branch) && (
            <div style={{ marginTop: 4, display: 'flex', flexWrap: 'wrap', gap: '2px 12px', fontSize: 11, color: 'var(--text-muted)', fontFamily: 'monospace' }}>
              {b.schedule && (
                <span>
                  {t('bots.schedule', { schedule: b.schedule, next: wakeIsDue(b.next_wake) ? t('bots.due') : fmtClock(b.next_wake as string) })}
                </span>
              )}
              {b.daily_budget ? (
                <span title={t('bots.budget', { used: b.tokens_today || 0, limit: b.daily_budget })}>
                  {t('bots.budget', { used: fmtTokens(b.tokens_today || 0), limit: fmtTokens(b.daily_budget as number) })}
                </span>
              ) : (b.tokens_today || 0) > 0 ? (
                <span>{t('bots.budget', { used: fmtTokens(b.tokens_today || 0), limit: '∞' })}</span>
              ) : null}
              {b.branch && <span title={b.work_dir || b.branch}>{t('bots.branch', { branch: b.branch })}</span>}
            </div>
          )}
          {b.last_output && (
            <pre
              onClick={() => toggle(b.name)}
              style={{
                marginTop: 8, padding: '8px 10px', background: 'var(--bg-secondary, #171a21)', borderRadius: 6,
                border: '1px solid var(--border-color)', fontSize: 11, lineHeight: 1.5, color: 'var(--text-secondary, #aab)',
                whiteSpace: 'pre-wrap', wordBreak: 'break-word', margin: 0, cursor: 'pointer',
                maxHeight: expanded.has(b.name) ? undefined : '3em', overflow: 'hidden',
              }}
            >{b.last_output}</pre>
          )}
          {/* Direct message input */}
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginTop: 8 }}>
            <input
              value={drafts[b.name] || ''}
              onChange={(e) => setDrafts((prev) => ({ ...prev, [b.name]: e.target.value }))}
              onKeyDown={(e) => { if (e.key === 'Enter') sendMessage(b.name); }}
              placeholder={t('bots.messagePlaceholder', { name: b.name })}
              style={inputStyle}
            />
            <button
              onClick={() => sendMessage(b.name)}
              disabled={busy || !(drafts[b.name] || '').trim()}
              className="interactive"
              title={t('bots.send')}
              aria-label={t('bots.send')}
              style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--accent, #4f6ef7)', cursor: 'pointer', padding: '5px 10px', display: 'flex', borderRadius: 6 }}
            ><Send size={12} /></button>
          </div>

          {/* Replayable turn transcript */}
          {openChats.has(b.name) && (
            <div style={{ marginTop: 10, paddingTop: 10, borderTop: '1px solid var(--border-color)' }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 8 }}>
                <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-secondary, #aab)' }}>
                  {t('bots.chatTitle', { name: b.name })}
                </span>
                {b.model && <span style={{ fontSize: 10, color: 'var(--text-muted)', fontFamily: 'monospace' }}>{b.model}</span>}
                <button
                  onClick={() => toggleChat(b.name)}
                  className="interactive"
                  style={{ marginLeft: 'auto', background: 'none', border: 'none', color: 'var(--text-muted)', cursor: 'pointer', fontSize: 12, borderRadius: 6, padding: '2px 8px' }}
                >{t('bots.close')}</button>
              </div>
              {(() => {
                const turns = transcripts[b.name];
                if (!turns) {
                  return <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.chatLoading')}</div>;
                }
                if (turns.length === 0) {
                  return <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.chatEmpty')}</div>;
                }
                return turns.slice().reverse().map((turn) => (
                  <div key={turn.id} style={{ marginBottom: 10, paddingLeft: 8, borderLeft: `2px solid ${turn.status === 'done' ? '#4caf50' : turn.status === 'error' ? '#e06c6c' : turn.status === 'interrupted' ? '#e6a23c' : '#4f6ef7'}` }}>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 10, color: 'var(--text-muted)', fontFamily: 'monospace' }}>
                      <span style={{ color: 'var(--accent, #4f6ef7)' }}>{turn.from === 'log' ? t('bots.restored') : turn.from === 'user' || !turn.from ? t('bots.you') : turn.from}</span>
                      <span>{turn.started ? new Date(turn.started).toLocaleTimeString() : ''}</span>
                      <span>{t(`bots.turnStatus.${turn.status}`)}</span>
                      {typeof turn.tokens === 'number' && turn.tokens > 0 && <span>{t('bots.tokens', { count: turn.tokens })}</span>}
                    </div>
                    {turn.input && (
                      <div style={{ marginTop: 3, fontSize: 11, color: 'var(--text-primary)', whiteSpace: 'pre-wrap', wordBreak: 'break-word' }}>{turn.input}</div>
                    )}
                    {turn.activity && turn.activity.length > 0 && (
                      <details style={{ marginTop: 4 }}>
                        <summary style={{ fontSize: 10, color: 'var(--text-muted)', cursor: 'pointer' }}>
                          {t('bots.activity', { count: turn.activity.length })}
                        </summary>
                        <pre style={{ margin: '4px 0 0', padding: '6px 8px', background: 'var(--bg-secondary, #171a21)', borderRadius: 6, border: '1px solid var(--border-color)', fontSize: 10, lineHeight: 1.5, color: 'var(--text-muted)', whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: '10em', overflow: 'auto' }}>{turn.activity.join('\n')}</pre>
                      </details>
                    )}
                    {turn.output && (
                      <pre style={{ margin: '4px 0 0', padding: '6px 8px', background: 'var(--bg-secondary, #171a21)', borderRadius: 6, border: '1px solid var(--border-color)', fontSize: 11, lineHeight: 1.5, color: 'var(--text-secondary, #aab)', whiteSpace: 'pre-wrap', wordBreak: 'break-word', maxHeight: '16em', overflow: 'auto' }}>{turn.output}</pre>
                    )}
                  </div>
                ));
              })()}
            </div>
          )}
        </div>
      ))}

      {/* Bus history (collaboration timeline) */}
      {history.length > 0 && (
        <div style={{ marginTop: 20 }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-secondary, #aab)', marginBottom: 8 }}>
            {t('bots.historyTitle')}
          </div>
          {history.slice(-20).reverse().map((m, i) => (
            <div key={i} style={{ display: 'flex', gap: 8, fontSize: 11, padding: '3px 0', fontFamily: 'monospace' }}>
              <span style={{ color: 'var(--text-muted)', minWidth: 44 }}>
                {m.time ? new Date(m.time).toLocaleTimeString() : ''}
              </span>
              <span style={{ color: 'var(--accent, #4f6ef7)', minWidth: 60 }}>{m.from}→{m.to}</span>
              <span style={{ color: 'var(--text-muted)', minWidth: 36 }}>[{m.type}]</span>
              <span style={{ color: 'var(--text-secondary, #aab)', flex: 1, wordBreak: 'break-all' }}>
                {m.content.length > 120 ? m.content.slice(0, 120) + '…' : m.content}
              </span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
