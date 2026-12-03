import React from 'react';
import type { MutableRefObject } from 'react';
import { useTranslation } from 'react-i18next';
import FileTree from '../components/FileTree';
import TodoPanel from '../components/TodoPanel';
import CheckpointPanel from '../components/CheckpointPanel';
import LspPanel from '../components/LspPanel';
import GitPanel from '../components/GitPanel';
import KnowledgePanel from '../components/KnowledgePanel';
import GoalPanel from '../components/GoalPanel';
import McpPanel from '../components/McpPanel';
import type { Session, Workspace } from '../stores/appStore';

interface ChatPageRightSidebarProps {
  activeWorkspace?: Workspace;
  fileActions: Array<[string, string]>;
  setInput: React.Dispatch<React.SetStateAction<string>>;
  sendRef: MutableRefObject<(() => Promise<void>) | null>;
  onCompact: () => void;
  ctxWindow: number;
  ctxWindowLabel: string;
  tokenUsage: { input: number; output: number; cacheHit: number; cost: string; saved: number };
  session?: Session;
  now: number;
}

export default function ChatPageRightSidebar(props: ChatPageRightSidebarProps) {
  const { t } = useTranslation();
  return (
  <>
      {/* Right sidebar — iCode overview panels */}
      <div style={{
        width: 250, minWidth: 250, borderLeft: '0.5px solid var(--border-color)',
        background: 'var(--bg-secondary)', padding: '16px 14px', overflowY: 'auto',
        fontSize: 12, color: 'var(--text-secondary)', display: 'flex', flexDirection: 'column', gap: 14,
      }}>
        {/* Workspace file tree — shown when the active workspace is bound
            to a real local directory. Double-click inserts @path into the
            input; right-click offers ask/explain/optimize actions. */}
        {props.activeWorkspace?.path && (
          <div className="card" style={{ padding: 0, overflow: 'hidden', height: 300, display: 'flex', flexDirection: 'column' }}>
            <FileTree
              path={props.activeWorkspace.path}
              onInsertPath={(p) => props.setInput((prev) => prev ? `${prev} ${p}` : p)}
              onAction={(action, path) => {
                const prompts: Record<string, string> = {
                  ask: '请回答关于该文件的问题',
                  explain: `请解释该文件的内容与作用：${path}`,
                  optimize: `请审查并优化该文件，指出问题并给出改进建议：${path}`,
                };
                const msg = prompts[action] || prompts.ask;
                if (action === 'ask') {
                  // Ask mode just inserts the path so the user can type their
                  // question — matches the VS Code extension UX.
                  props.setInput((prev) => prev ? `${prev} ${path}` : path);
                } else {
                  props.setInput(msg);
                  // Send immediately for explain/optimize (deterministic actions).
                  if (props.sendRef.current) {
                    setTimeout(() => props.sendRef.current!(), 0);
                  }
                }
              }}
            />
          </div>
        )}

        {/* Files touched by agent */}
        {props.fileActions.length > 0 && (
            <div className="card" style={{ padding: 12 }}>
              <div style={{ fontSize: 11, color: 'var(--text-muted)', marginBottom: 8, fontWeight: 500 }}>
                {t('chat.props.fileActions')} · {props.fileActions.length}
              </div>
              {props.fileActions.map(([path, action]) => (
                <div key={path} style={{
                  display: 'flex', alignItems: 'center', gap: 6,
                  padding: '3px 0', fontSize: 11, fontFamily: 'var(--font-mono)',
                }}>
                  <span style={{
                    color: action === 'write' || action === 'edit' ? 'var(--accent)' : 'var(--text-muted)',
                    fontSize: 10, flexShrink: 0,
                  }}>
                    {action === 'write' ? '✎' : action === 'edit' ? '✏' : '☷'}
                  </span>
                  <span style={{
                    overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'props.nowrap',
                    color: action !== 'read' ? 'var(--text-primary)' : 'var(--text-muted)',
                  }}>
                    {path.split('/').pop() || path}
                  </span>
                </div>
              ))}
            </div>
        )}

        {/* Card 1: Context Window — click to compress (/compact) */}
        <div
          className="card interactive"
          onClick={props.onCompact}
          title={t('chat.ctxClickCompact')}
          style={{ padding: 14, cursor: 'pointer' }}
        >
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 10 }}>
            <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-primary)' }}>{t('chat.contextWindow')}</span>
            <span style={{ fontSize: 10, color: 'var(--text-muted)' }}>{props.ctxWindowLabel}</span>
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
            {/* Circular progress */}
            <svg width="56" height="56" viewBox="0 0 56 56">
              <circle cx="28" cy="28" r="24" fill="none" stroke="var(--border-color)" strokeWidth="3" />
              <circle
                cx="28" cy="28" r="24" fill="none"
                stroke="var(--success)" strokeWidth="3"
                strokeDasharray={`${Math.min(props.tokenUsage.input / props.ctxWindow, 1) * 150.8} 150.8`}
                strokeLinecap="round"
                transform="rotate(-90 28 28)"
              />
              <text x="28" y="32" textAnchor="middle" fontSize="11" fontWeight="600" fill="var(--text-primary)">
                {Math.min((props.tokenUsage.input / props.ctxWindow) * 100, 100).toFixed(0)}%
              </text>
            </svg>
            <div style={{ flex: 1 }}>
              <div style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('chat.used')}</div>
              <div style={{ fontSize: 14, fontWeight: 600, color: 'var(--text-primary)' }}>
                {(props.tokenUsage.input / 1000).toFixed(1)}K
              </div>
              <div style={{ fontSize: 10, color: 'var(--text-muted)', marginTop: 4 }}>
                {t('chat.ctxOf')} {props.ctxWindowLabel}
              </div>
            </div>
          </div>
        </div>

        {/* Card 2: Session Metrics */}
        <div className="card" style={{ padding: 14 }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-primary)', marginBottom: 10 }}>
            {t('chat.sessionMetrics')}
          </div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
            <div>
              <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>{t('token.cacheHit')}</div>
              <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--success)' }}>
                {props.tokenUsage.cacheHit > 0
                  ? ((props.tokenUsage.cacheHit / (props.tokenUsage.input + props.tokenUsage.output + 1)) * 100).toFixed(1) + '%'
                  : '0%'}
              </div>
            </div>
            <div>
              <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>{t('chat.runTime')}</div>
              <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-primary)' }}>
                {props.session?.createdAt
                  ? Math.max(0, Math.floor((props.now - props.session.createdAt) / 1000)) + 's'
                  : '0s'}
              </div>
            </div>
            <div>
              <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>{t('chat.totalTokens')}</div>
              <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-primary)' }}>
                {(props.tokenUsage.input + props.tokenUsage.output).toLocaleString()}
              </div>
            </div>
            <div>
              <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>{t('chat.estCost')}</div>
              <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--accent)' }}>
                {props.tokenUsage.cost}
              </div>
            </div>
          </div>
        </div>

        {/* Card 3: Usage Breakdown */}
        <div className="card" style={{ padding: 14 }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-primary)', marginBottom: 10 }}>
            {t('chat.usageBreakdown')}
          </div>
          <div style={{ display: 'flex', gap: 4, height: 6, borderRadius: 3, overflow: 'hidden', marginBottom: 8 }}>
            {(() => {
              const total = props.tokenUsage.input + props.tokenUsage.output;
              if (total === 0) return <div style={{ flex: 1, background: 'var(--bg-tertiary)' }} />;
              const inputPct = (props.tokenUsage.input / total) * 100;
              const outputPct = (props.tokenUsage.output / total) * 100;
              const cachePct = props.tokenUsage.cacheHit > 0 ? Math.min((props.tokenUsage.cacheHit / total) * 100, 30) : 0;
              return (
                <>
                  <div style={{ width: `${inputPct - cachePct/2}%`, background: 'var(--accent)' }} />
                  <div style={{ width: `${cachePct}%`, background: 'var(--success)' }} />
                  <div style={{ width: `${outputPct}%`, background: 'var(--warning)' }} />
                </>
              );
            })()}
          </div>
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 4, fontSize: 10, color: 'var(--text-muted)' }}>
            <div>● <span style={{ color: 'var(--accent)' }}>{t('token.input')}</span> {props.tokenUsage.input.toLocaleString()}</div>
            <div>● <span style={{ color: 'var(--success)' }}>{t('token.cacheHit')}</span> {props.tokenUsage.cacheHit.toLocaleString()}</div>
            <div>● <span style={{ color: 'var(--warning)' }}>{t('token.output')}</span> {props.tokenUsage.output.toLocaleString()}</div>
          </div>
        </div>

        {/* Todo & Checkpoint & LSP & Git & Knowledge panels */}
        <TodoPanel />
        <CheckpointPanel />
        <LspPanel />
        <GitPanel />
        <KnowledgePanel />
        <GoalPanel />
        <McpPanel />
      </div>
  </>
  );
}
