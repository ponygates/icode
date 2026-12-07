import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import { useAppStore } from '../stores/appStore';
import { ArrowLeft, Bot, Play, RefreshCw, Send, Square, Radio, ShieldCheck } from 'lucide-react';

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
  tokens_today?: number;
  daily_budget?: number;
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

type Decision = 'allow' | 'allow_all' | 'deny';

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
  const [loaded, setLoaded] = useState(false);
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [wakeDraft, setWakeDraft] = useState('');
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);

  const load = useCallback(async () => {
    if (!backendUrl || inFlight.current) return;
    inFlight.current = true;
    try {
      const r = await fetch(`${backendUrl}/api/bots`);
      if (r.ok) {
        const d = await r.json();
        setBots((d.bots || []) as BotStatus[]);
        setHistory((d.history || []) as BotMessage[]);
        setDropped(d.dropped || 0);
        setPending((d.pending || []) as BotPending[]);
      }
    } catch {
      // Server briefly unreachable — keep the previous snapshot.
    }
    inFlight.current = false;
    setLoaded(true);
  }, [backendUrl]);

  useEffect(() => {
    load();
    const timer = window.setInterval(load, 2000);
    return () => window.clearInterval(timer);
  }, [load]);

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
      {/* Header */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 12, marginBottom: 8 }}>
        <button
          onClick={() => navigate('/')}
          title={t('shortcuts.close')}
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
          {dropped > 0 && (
            <span title={t('bots.droppedHint')} style={{ fontSize: 12, color: '#e06c6c', border: '1px solid #e06c6c44', borderRadius: 999, padding: '3px 10px' }}>
              {t('bots.dropped', { count: dropped })}
            </span>
          )}
          {anyStopped && (
            <button
              onClick={startAll}
              disabled={busy}
              title={t('bots.startAll')}
              style={{ background: 'none', border: '1px solid var(--border-color)', color: '#4caf50', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
            ><Play size={14} /></button>
          )}
          <button
            onClick={stopAll}
            disabled={busy}
            title={t('bots.stopAll')}
            style={{ background: 'none', border: '1px solid var(--border-color)', color: '#e06c6c', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
          ><Square size={14} /></button>
          <button
            onClick={load}
            title={t('bots.refresh')}
            style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--text-muted)', cursor: 'pointer', padding: 6, display: 'flex', borderRadius: 6 }}
          ><RefreshCw size={14} /></button>
        </div>
      </div>

      {/* Wake broadcast bar */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 8, margin: '14px 0 18px' }}>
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

      {/* Squad cards */}
      {loaded && bots.length === 0 && (
        <div style={{ marginTop: 48, textAlign: 'center', color: 'var(--text-muted)', fontSize: 13 }}>
          <Bot size={36} style={{ opacity: 0.4, marginBottom: 10 }} />
          <div>{t('bots.empty')}</div>
        </div>
      )}
      {bots.map((b) => (
        <div key={b.name} style={cardStyle}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <Bot size={14} color="var(--text-muted)" />
            <span style={{ fontFamily: 'monospace', fontSize: 13, color: 'var(--text-primary)', fontWeight: 600 }}>@{b.name}</span>
            <span style={{ fontSize: 11, color: statusColor[b.status], border: `1px solid ${statusColor[b.status]}44`, borderRadius: 999, padding: '1px 8px' }}>
              {t(`bots.status.${b.status}`)}
            </span>
            <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.rounds', { count: b.rounds })}</span>
            {b.tokens_total > 0 && (
              <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('bots.tokens', { count: b.tokens_total })}</span>
            )}
            {(b.pending || 0) > 0 && (
              <span style={{ marginLeft: 'auto', fontSize: 11, fontWeight: 600, color: '#e6a23c' }}>
                {t('bots.waitingApproval')} · {b.pending}
              </span>
            )}
          </div>
          <div style={{ marginTop: 4, fontSize: 12, color: 'var(--text-secondary, #aab)' }}>{b.identity}</div>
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
              style={{ background: 'none', border: '1px solid var(--border-color)', color: 'var(--accent, #4f6ef7)', cursor: 'pointer', padding: '5px 10px', display: 'flex', borderRadius: 6 }}
            ><Send size={12} /></button>
          </div>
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
