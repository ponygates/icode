import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import { Section, Toggle } from './primitives';
import { selectStyle, kbdStyle, plusStyle, sliderStyle } from './settingsStyles';

// ═══════════════════════════════════════════════════
// Page: Desktop — launch-on-login, backend port, hotkey
// ═══════════════════════════════════════════════════

export function PageDesktop({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  const [portDraft, setPortDraft] = useState<string>(store.serverPort ? String(store.serverPort) : '');

  const applyPort = () => {
    const trimmed = portDraft.trim();
    if (trimmed === '') {
      store.setServerPort(0); // 0 = auto
      return;
    }
    const n = parseInt(trimmed, 10);
    if (!isNaN(n) && n > 0 && n <= 65535) {
      store.setServerPort(n);
    } else {
      // Invalid — revert to the persisted value.
      setPortDraft(store.serverPort ? String(store.serverPort) : '');
    }
  };

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 20 }}>
      {/* Launch on login */}
      <Section title={t('settings.autostart')} desc={t('settings.autostartDesc')}>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
          <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>{t('settings.autostartLabel')}</span>
          <Toggle on={store.autostart} onChange={(v) => store.setAutostart(v)} />
        </div>
      </Section>

      {/* Backend port */}
      <Section title={t('settings.serverPort')} desc={t('settings.serverPortDesc')}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
          <input
            type="number" min={0} max={65535}
            value={portDraft}
            placeholder={t('settings.serverPortPlaceholder')}
            onChange={(e) => setPortDraft(e.target.value)}
            onBlur={applyPort}
            onKeyDown={(e) => { if (e.key === 'Enter') applyPort(); }}
            style={{ ...selectStyle, width: 140 }}
          />
          <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{t('settings.serverPortHint')}</span>
        </div>
        {store.serverPort > 0 && (
          <div style={{ fontSize: 11, color: 'var(--success)', marginTop: 6 }}>
            {t('settings.serverPortActive', { port: store.serverPort })}
          </div>
        )}
      </Section>

      {/* Deep thinking (Anthropic extended thinking) — opencode-style
          yellow slider: amber→gold gradient fill + glowing thumb, preset stops */}
      <Section title={t('settings.thinkingTitle')} desc={t('settings.thinkingDesc')}>
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
          <span style={{ fontSize: 12, color: 'var(--text-secondary)' }}>{t('settings.thinkingLabel')}</span>
          <Toggle on={store.thinkingTokens > 0} onChange={(v) => store.setThinkingTokens(v ? 4096 : 0)} />
        </div>
        {store.thinkingTokens > 0 && (
          <div style={{ marginTop: 12 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
               <div style={{ position: 'relative', flex: 1, display: 'flex', alignItems: 'center' }}>
                 <div
                   className="think-track-fill"
                   style={{ width: `${(store.thinkingTokens - 1024) / (32768 - 1024) * 100}%` }}
                 />
                 <input
                   className="think-slider"
                   type="range" min={1024} max={32768} step={1024}
                   value={store.thinkingTokens}
                   onChange={(e) => {
                     const n = parseInt(e.target.value, 10);
                     if (!isNaN(n)) store.setThinkingTokens(n);
                   }}
                   style={sliderStyle}
                 />
               </div>
              <span style={{
                fontSize: 11, fontWeight: 600, minWidth: 44, textAlign: 'right',
                color: '#fde047', fontFamily: 'var(--font-mono)',
                textShadow: '0 0 12px rgba(250,204,21,0.35)',
              }}>
                {(store.thinkingTokens / 1024).toFixed(0)}k
              </span>
            </div>
            {/* Preset stops — click to snap, mirrors opencode's segmented feel */}
            <div style={{ display: 'flex', gap: 6, marginTop: 8 }}>
              {[4096, 8192, 16384, 32768].map((v) => (
                <button
                  key={v}
                  onClick={() => store.setThinkingTokens(v)}
                  style={{
                    flex: 1, padding: '3px 0', fontSize: 10, borderRadius: 5,
                    cursor: 'pointer', fontFamily: 'var(--font-mono)',
                    background: store.thinkingTokens === v
                      ? 'linear-gradient(90deg, rgba(245,158,11,0.30), rgba(250,204,21,0.18))'
                      : 'var(--bg-tertiary)',
                    border: `0.5px solid ${store.thinkingTokens === v ? 'rgba(250,204,21,0.55)' : 'var(--border-color)'}`,
                    color: store.thinkingTokens === v ? '#fde047' : 'var(--text-muted)',
                    boxShadow: store.thinkingTokens === v ? '0 0 8px rgba(250,204,21,0.18)' : 'none',
                    transition: 'all 0.12s ease',
                  }}
                >
                  {v / 1024}k
                </button>
              ))}
            </div>
            <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 6 }}>{t('settings.thinkingBudgetHint')}</div>
          </div>
        )}
      </Section>

      {/* Global hotkey */}
      <Section title={t('settings.hotkeyTitle')} desc={t('settings.hotkeyDesc')}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 4, padding: '4px 0' }}>
          <kbd style={kbdStyle}>Ctrl</kbd><span style={plusStyle}>+</span>
          <kbd style={kbdStyle}>Shift</kbd><span style={plusStyle}>+</span>
          <kbd style={kbdStyle}>Space</kbd>
        </div>
        <ul style={{ margin: '8px 0 0', paddingLeft: 18, fontSize: 11, color: 'var(--text-muted)', lineHeight: 1.7 }}>
          <li>{t('settings.hotkeyWindows')}</li>
          <li>{t('settings.hotkeyMacLinux')}</li>
        </ul>
      </Section>
    </div>
  );
}

