import React, { useState, useEffect } from 'react';
import { useTranslation } from 'react-i18next';
import {
  loadShortcuts, saveShortcuts, resetShortcuts, matchesBinding, recordBinding, bindingLabel,
  SHORTCUT_ACTIONS, type ShortcutAction, type ShortcutBinding,
} from '../../lib/shortcuts';
import { Section } from './primitives';

// ═══════════════════════════════════════════════════════════════
// Page: Shortcuts
// ═══════════════════════════════════════════════════════════════

export function PageShortcuts() {
  const { t } = useTranslation();
  const [bindings, setBindings] = useState<Record<ShortcutAction, ShortcutBinding>>(loadShortcuts);
  // Which action is currently waiting for a new key combo, or null.
  const [recording, setRecording] = useState<ShortcutAction | null>(null);
  const [notice, setNotice] = useState('');

  // While recording, capture the next keydown anywhere and save it. The
  // capture-phase listener runs before the app's own global handlers, so the
  // newly-bound combo can't fire its action during recording.
  useEffect(() => {
    if (!recording) return;
    const onKey = (e: KeyboardEvent) => {
      e.preventDefault();
      e.stopPropagation();
      const b = recordBinding(e);
      if (b === null) { // Esc → cancel recording
        setRecording(null);
        return;
      }
      // Reject a combo already used by another action to avoid dead bindings.
      const clash = SHORTCUT_ACTIONS.find(
        (a) => a !== recording && matchesBinding(e as unknown as KeyboardEvent, bindings[a]),
      );
      if (clash) {
        setNotice(t('shortcuts.clash', '该组合键已被「{{action}}」使用', { action: t(`shortcuts.${clash}`) }));
        setRecording(null);
        return;
      }
      const next = { ...bindings, [recording]: b };
      setBindings(next);
      saveShortcuts(next);
      setRecording(null);
      setNotice('');
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [recording, bindings, t]);

  const resetAll = () => {
    resetShortcuts();
    setBindings(loadShortcuts());
    setRecording(null);
    setNotice(t('shortcuts.resetDone'));
  };

  return (
    <Section title={t('settings.pageShortcuts')} desc={t('shortcuts.editHint', '点击右侧按键，按下新的组合键即可修改；Esc 取消。')}>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
        {SHORTCUT_ACTIONS.map((action) => (
          <button
            key={action}
            onClick={() => setRecording(recording === action ? null : action)}
            style={{
              display: 'flex', justifyContent: 'space-between', alignItems: 'center',
              padding: '6px 10px', borderRadius: 6, fontSize: 12,
              color: 'var(--text-secondary)', background: 'transparent', border: 'none',
              cursor: 'pointer', width: '100%', textAlign: 'left',
            }}
          >
            <span>{t(`shortcuts.${action}`)}</span>
            <kbd style={{
              fontSize: 10, background: 'var(--bg-primary)', padding: '2px 7px', borderRadius: 4,
              border: recording === action ? '1px solid var(--accent)' : '1px solid var(--border-color)',
              color: recording === action ? 'var(--accent)' : 'var(--text-muted)',
              fontFamily: 'var(--font-mono)', whiteSpace: 'nowrap',
            }}>
              {recording === action ? t('shortcuts.recording') : bindingLabel(bindings[action])}
            </kbd>
          </button>
        ))}
      </div>
      <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginTop: 10 }}>
        <button
          onClick={resetAll}
          style={{
            padding: '4px 12px', borderRadius: 6, fontSize: 11, cursor: 'pointer',
            background: 'var(--bg-primary)', border: '1px solid var(--border-color)',
            color: 'var(--text-secondary)',
          }}
        >
          {t('shortcuts.reset')}
        </button>
        {notice && <span style={{ fontSize: 11, color: 'var(--warning)' }}>{notice}</span>}
      </div>
    </Section>
  );
}

