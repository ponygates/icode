import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useNavigate } from 'react-router-dom';
import { useAppStore } from '../stores/appStore';
import { ArrowLeft, Bot, RefreshCw, Send, Square, Radio } from 'lucide-react';

// Desktop iBot squad view (M2): resident bots from the engine's BotManager.
// Three zones: the squad cards (identity/status/rounds/last output + direct
// message), the bus history (collaboration timeline), and the wake broadcast
// bar. Polling is 2s — collaboration is live, and GET /api/bots returns
// compact snapshots plus a bounded history tail.

interface BotStatus {
  name: string;
  identity: string;
  status: 'idle' | 'working' | 'stopped';
  last_output: string;
  last_wake: string;
  tokens_total: number;
  rounds: number;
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

// 每张卡片的输入框是独立 state；集中在父组件避免卡片重挂丢失草稿。
export default function BotsPage(): React.ReactElement {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const backendUrl = useAppStore((s) => s.backendUrl);
  const [bots, setBots] = useState<BotStatus[]>([]);
  const [history, setHistory] = useState<BotMessage[]>([]);
  const [dropped, setDropped] = useState(0);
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
          {dropped > 0 && (
            <span title={t('bots.droppedHint')} style={{ fontSize: 12, color: '#e06c6c', border: '1px solid #e06c6c44', borderRadius: 999, padding: '3px 10px' }}>
              {t('bots.dropped', { count: dropped })}
            </span>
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
          </div>
          <div style={{ marginTop: 4, fontSize: 12, color: 'var(--text-secondary, #aab)' }}>{b.identity}</div>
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
