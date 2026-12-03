import React from 'react';
import { useTranslation } from 'react-i18next';
import { ShieldAlert } from 'lucide-react';
import type { Decision } from '../lib/approval';
import type { PermissionRequest } from './ChatPage.shared';

interface PermissionDialogProps {
  entry: { req: PermissionRequest; sid: string };
  error: string | null;
  submitting: boolean;
  dialogRef: React.RefObject<HTMLDivElement>;
  onSubmit: (entry: { req: PermissionRequest; sid: string }, decision: Decision, alwaysForSession?: boolean) => void;
}

export default function PermissionDialog(props: PermissionDialogProps) {
  const { t } = useTranslation();
  return (
      <div style={{
        position: 'fixed', inset: 0, background: 'rgba(0,0,0,0.55)',
        display: 'flex', alignItems: 'center', justifyContent: 'center', zIndex: 1000,
      }}>
        <div className="elevated" ref={props.dialogRef}
          role="dialog" aria-modal="true" aria-labelledby="perm-dialog-title"
          style={{
          width: 440, maxWidth: '90vw',
          borderRadius: 12,
          padding: 20, boxShadow: '0 20px 60px rgba(0,0,0,0.45)',
          animation: 'scaleIn 0.18s ease-out',
          // Risk-tiered border (P2-A): high = red, low = calm accent,
          // medium/unset = the familiar warning yellow. Mirrors the TUI's
          // three-colour approval box (render.go).
          border: `1px solid ${props.entry.req.severity === 'high'
            ? 'var(--error)'
            : props.entry.req.severity === 'low'
              ? 'var(--accent)'
              : 'var(--warning)'}`,
        }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginBottom: 12 }}>
            <ShieldAlert size={20} aria-hidden style={{
              color: props.entry.req.severity === 'high'
                ? 'var(--error)'
                : props.entry.req.severity === 'low'
                  ? 'var(--accent)'
                  : 'var(--warning)',
            }} />
            <div id="perm-dialog-title" style={{ fontSize: 14, fontWeight: 600, color: 'var(--text-primary)' }}>
              {props.entry.req.severity === 'high'
                ? `⚠ ${t('permission.titleHigh')}`
                : t('permission.title')}
            </div>
          </div>
          <div style={{
            fontSize: 13, color: 'var(--text-secondary)', lineHeight: 1.7,
            background: 'var(--bg-primary)', borderRadius: 8, padding: '10px 12px',
            marginBottom: 16, wordBreak: 'break-word',
          }}>
            <div style={{ color: 'var(--text-muted)', fontSize: 11, marginBottom: 4 }}>
              {t('permission.tool')}: <span style={{ color: 'var(--accent)' }}>{props.entry.req.tool}</span>
            </div>
            {/* Edit prompts arrive as unified-diff-ish lines ("- " old, "+ "
                new) from the backend; colour additions/deletions like the
                TUI (green/red) instead of one flat blob. */}
            {(props.entry.req.prompt || t('permission.confirm')).split('\n').map((line, i) => (
              <div key={i} style={{
                color: line.startsWith('+ ')
                  ? 'var(--success)'
                  : line.startsWith('- ')
                    ? 'var(--error)'
                    : undefined,
                whiteSpace: 'pre-wrap',
                fontFamily: line.startsWith('+ ') || line.startsWith('- ') ? 'var(--font-mono)' : undefined,
              }}>{line}</div>
            ))}
            {!!props.entry.req.strikes && (
              <div style={{ color: 'var(--warning)', fontSize: 11, marginTop: 8 }}>
                {props.entry.req.strikes >= (props.entry.req.threshold || 3)
                  ? `⚠ ${t('permission.strikeEscalated', { n: props.entry.req.strikes })}`
                  : t('permission.strikeProgress', {
                      n: props.entry.req.strikes,
                      t: props.entry.req.threshold || 3,
                    })}
              </div>
            )}
          </div>
          {props.error && (
            <div role="alert" style={{ color: 'var(--error)', fontSize: 12, marginBottom: 12 }}>
              {props.error}
            </div>
          )}
          <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end' }}>
            <button
              disabled={props.submitting}
              onClick={() => props.onSubmit(props.entry, 'deny')}
              style={{
                padding: '7px 14px', borderRadius: 6, cursor: 'pointer', fontSize: 12,
                border: '1px solid var(--border-color)', background: 'var(--bg-primary)',
                color: 'var(--text-secondary)',
              }}
            >
              {t('permission.deny')}
            </button>
            <button
              disabled={props.submitting}
              onClick={() => props.onSubmit(props.entry, 'allow_all')}
              style={{
                padding: '7px 14px', borderRadius: 6, cursor: 'pointer', fontSize: 12,
                border: '1px solid var(--border-color)', background: 'var(--bg-primary)',
                color: 'var(--text-secondary)',
              }}
            >
              {t('permission.allowAll')}
            </button>
            <button
              disabled={props.submitting}
              onClick={() => props.onSubmit(props.entry, 'allow', true)}
              style={{
                padding: '7px 14px', borderRadius: 6, cursor: 'pointer', fontSize: 12,
                border: '1px solid var(--accent)', background: 'var(--accent-soft)',
                color: 'var(--accent)', fontWeight: 500,
              }}
            >
              {t('permission.allowToolAlways')}
            </button>
            <button
              disabled={props.submitting}
              onClick={() => props.onSubmit(props.entry, 'allow')}
              style={{
                padding: '7px 14px', borderRadius: 6, cursor: 'pointer', fontSize: 12,
                border: 'none', background: 'var(--accent)', color: '#000', fontWeight: 500,
              }}
            >
              {t('permission.allow')}
            </button>
          </div>
        </div>
      </div>
  );
}
