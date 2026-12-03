import React from 'react';
import { useTranslation } from 'react-i18next';
import { Edit3, ChevronDown, RefreshCw, Download, FileJson, Upload, GitBranch, Plus, Eraser } from 'lucide-react';
import { useAppStore, type Model, type Session } from '../stores/appStore';
import WorkspaceSwitcher from '../components/WorkspaceSwitcher';
import { apiClearSession } from '../lib/sessionMessages';

interface ChatPageHeaderProps {
  session?: Session;
  sessionId: string | null;
  backendUrl: string | null;
  selectedModel: string;
  currentModel?: Model;
  onOpenModelPicker: () => void;
  onRefreshModels: () => Promise<void>;
  onFork: () => void;
}

export default function ChatPageHeader(props: ChatPageHeaderProps) {
  const { t } = useTranslation();
  const { onOpenModelPicker, onRefreshModels, onFork } = props;
  return (
  <>
    {/* Header — Apple style */}
    <div style={{
      display: 'flex', alignItems: 'center', justifyContent: 'space-between',
      padding: '14px 24px', borderBottom: '0.5px solid var(--border-color)',
      background: 'var(--bg-secondary)',
    }}>
      <div style={{ display: 'flex', alignItems: 'baseline', gap: 14 }}>
        <span style={{ fontSize: 18, fontWeight: 700, color: 'var(--text-primary)', letterSpacing: '-0.02em' }}>
          {props.session?.title || t('sidebar.chat')}
        </span>
        <button
          onClick={() => {
            const title = prompt(t('chat.sessionTitle'), props.session?.title || '');
            if (title && props.sessionId) {
              // Update session title
              useAppStore.setState(prev => ({
                sessions: prev.sessions.map(s =>
                  s.id === props.sessionId ? { ...s, title } : s
                ),
              }));
              // Persist to backend
              if (props.backendUrl) {
                fetch(`${props.backendUrl}/api/sessions/${props.sessionId}`, {
                  method: 'PUT',
                  headers: { 'Content-Type': 'application/json' },
                  body: JSON.stringify({ title }),
                }).catch(() => {});
              }
            }
          }}
          className="interactive"
          style={{
            background: 'none', border: 'none', color: 'var(--text-muted)',
            padding: 2, display: 'flex', alignItems: 'center', borderRadius: 4,
          }}
        >
          <Edit3 size={14} />
        </button>
        <button
          onClick={() => onOpenModelPicker()}
          className="interactive"
          title={t('shortcuts.switchModel', '切换模型')}
          style={{
            fontSize: 11, color: 'var(--text-muted)', fontWeight: 500,
            background: 'var(--bg-tertiary)', border: '0.5px solid var(--border-color)',
            padding: '3px 10px', borderRadius: 'var(--r-full)', cursor: 'pointer',
            display: 'flex', alignItems: 'center', gap: 4,
          }}
        >
          {props.currentModel?.name || props.selectedModel}
          <ChevronDown size={10} />
        </button>
        <button className="interactive" title={t('shortcuts.onRefreshModels', '刷新模型列表')}
          onClick={async () => {
            const btn = document.getElementById('hdr-refresh-btn');
            if (btn) btn.style.opacity = '0.5';
            await onRefreshModels();
            if (btn) btn.style.opacity = '1';
          }}
          id="hdr-refresh-btn"
          style={{
            background: 'none', border: '0.5px solid var(--border-color)',
            color: 'var(--text-muted)', padding: '3px 6px', borderRadius: 6,
            display: 'flex', alignItems: 'center', fontSize: 11, cursor: 'pointer',
          }}>
          <RefreshCw size={12} />
        </button>
      </div>

      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
        {/* Workspace switcher — clickable working-folder control (choose/switch) */}
        <WorkspaceSwitcher />
        {/* Export session */}
        <button className="interactive" title={t('chat.export')}
          onClick={() => {
            if (!props.session?.messages?.length) return;
            const md = props.session.messages.map(m =>
              `### ${m.role === 'user' ? '👤 ' + t('chat.user') : '🤖 iCode'}\n\n${m.content}\n`
            ).join('\n---\n\n');
            const blob = new Blob([md], { type: 'text/markdown' });
            const url = URL.createObjectURL(blob);
            const a = document.createElement('a');
            a.href = url;
            a.download = `icode-${props.session.title || 'session'}.md`;
            a.click();
            URL.revokeObjectURL(url);
          }}
          style={{
            background: 'none', border: '0.5px solid var(--border-color)',
            color: 'var(--text-muted)', padding: '4px 8px', borderRadius: 6,
            display: 'flex', alignItems: 'center', gap: 4, fontSize: 11,
          }}>
          <Download size={12} />
        </button>
        {/* Export session as JSON */}
        <button className="interactive" title={t('chat.exportJson')}
          onClick={async () => {
            if (!props.sessionId || !props.backendUrl) return;
            try {
              const res = await fetch(`${props.backendUrl}/api/sessions/${props.sessionId}`);
              if (!res.ok) return;
              const data = await res.json();
              const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json' });
              const url = URL.createObjectURL(blob);
              const a = document.createElement('a');
              a.href = url;
              a.download = `icode-${data.title || 'session'}.json`;
              a.click();
              URL.revokeObjectURL(url);
            } catch { /* ignore */ }
          }}
          style={{
            background: 'none', border: '0.5px solid var(--border-color)',
            color: 'var(--text-muted)', padding: '4px 8px', borderRadius: 6,
            display: 'flex', alignItems: 'center', gap: 4, fontSize: 11,
          }}>
          <FileJson size={12} />
        </button>
        {/* Import session from JSON */}
        <button className="interactive" title={t('chat.import')}
          onClick={() => {
            const input = document.createElement('input');
            input.type = 'file';
            input.accept = '.json,application/json';
            input.onchange = async () => {
              const file = input.files?.[0];
              if (!file || !props.backendUrl) return;
              try {
                const body = JSON.parse(await file.text());
                const res = await fetch(`${props.backendUrl}/api/sessions/import`, {
                  method: 'POST',
                  headers: { 'Content-Type': 'application/json' },
                  body: JSON.stringify(body),
                });
                const result = await res.json();
                if (res.ok && result?.session?.id) {
                  await useAppStore.getState().loadSessions();
                  useAppStore.getState().setActiveSession(result.session.id);
                } else {
                  alert(result?.error || t('chat.importFailed'));
                }
              } catch {
                alert(t('chat.importFailed'));
              }
            };
            input.click();
          }}
          style={{
            background: 'none', border: '0.5px solid var(--border-color)',
            color: 'var(--text-muted)', padding: '4px 8px', borderRadius: 6,
            display: 'flex', alignItems: 'center', gap: 4, fontSize: 11,
          }}>
          <Upload size={12} />
        </button>
        {/* Branch session */}
        {props.sessionId && props.session?.messages && props.session.messages.length > 0 && (
          <button
            onClick={() => onFork()}
            title={t('chat.fork')}
            style={{
              background: 'none', border: '0.5px solid var(--border-color)',
              color: 'var(--text-secondary)', padding: '4px 10px',
              borderRadius: 6, display: 'flex',
              alignItems: 'center', gap: 4, fontSize: 12,
            }}>
            <GitBranch size={14} /> {t('chat.forkLabel')}
          </button>
        )}
        <button
          onClick={() => useAppStore.getState().createSession(props.selectedModel, props.currentModel?.provider || 'openrouter')}
          className="interactive"
          title={t('chat.newSession')}
          style={{
            background: 'none', border: '0.5px solid var(--border-color)',
            color: 'var(--text-secondary)', padding: '4px 10px',
            borderRadius: 6, display: 'flex',
            alignItems: 'center', gap: 4, fontSize: 12,
          }}
        >
          <Plus size={14} /> {t('chat.newSession')}
        </button>
        {props.sessionId && (
          <button
            onClick={() => {
              if (!props.sessionId) return;
              // Confirm-guard: clearing WIPES all messages of this session
              // in the shared SQLite history — unrecoverable, and the trash
              // cannot bring them back (only the empty shell survives).
              if (!window.confirm('确定清空本会话的全部消息吗？\n清空后消息将彻底删除、无法恢复（会话标题保留）。')) return;
              // Wipe messages in the shared SQLite history too, so the
              // cleared chat does not resurrect in the CLI.
              if (props.backendUrl && props.sessionId) {
                apiClearSession(props.backendUrl, props.sessionId).catch(() => {});
              }
              useAppStore.getState().clearMessages(props.sessionId);
            }}
            title={t('chat.clearChat') + '（删除全部消息，不可恢复）'}
            style={{
              background: 'none', border: '1px solid var(--border-color)',
              color: 'var(--text-secondary)', padding: '4px 10px',
              borderRadius: 6, cursor: 'pointer', display: 'flex',
              alignItems: 'center', gap: 4, fontSize: 12,
            }}
          >
            <Eraser size={14} />
          </button>
        )}
      </div>
    </div>


  </>
  );
}
