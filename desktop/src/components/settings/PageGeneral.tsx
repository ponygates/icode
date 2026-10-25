import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import {
  Shield, Moon, Sun, Monitor,
} from 'lucide-react';
import { Section } from './primitives';
import { selectStyle } from './settingsStyles';
import { VoiceSettings } from './VoiceSettings';

export function PageGeneral({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  const [theme, setTheme] = useState(() =>
    document.documentElement.getAttribute('data-theme') || 'dark');

  const applyTheme = (t: string) => {
    setTheme(t);
    const root = document.documentElement;
    if (t === 'auto') {
      root.setAttribute('data-theme', window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark');
    } else {
      root.setAttribute('data-theme', t);
    }
    localStorage.setItem('icode.theme', t);
    // Cross-UI sharing: persist to the backend config (tui.theme) so the TUI
    // picks the same theme on its next launch.
    if (store.backendUrl) {
      fetch(`${store.backendUrl}/api/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ tui: { theme: t === 'auto' ? '' : t } }),
      }).catch(() => {});
    }
  };

  return (
    <div style={{ display:'flex', flexDirection:'column', gap:20 }}>
      {/* Theme */}
      <Section title={t('settings.appearance')}>
        <div style={{ display:'flex', gap:6 }}>
          {[
            { v:'dark',  icon: Moon, label: t('settings.dark') },
            { v:'light', icon: Sun, label: t('settings.light') },
            { v:'auto',  icon: Monitor, label: t('settings.auto') },
          ].map(o => {
            const sel = theme === o.v;
            return (
              <button key={o.v} onClick={() => applyTheme(o.v)} style={{
                display:'flex', alignItems:'center', gap:6, padding:'8px 16px',
                borderRadius:8, border: sel ? '1.5px solid var(--accent)' : '1px solid var(--border-color)',
                background: sel ? 'var(--accent-soft)' : 'var(--bg-primary)',
                color: sel ? 'var(--accent)' : 'var(--text-secondary)',
                fontSize:12, fontWeight: sel?600:400, cursor:'pointer', flex:1, justifyContent:'center',
              }}>
                <o.icon size={13} />{o.label}
              </button>
            );
          })}
        </div>
      </Section>

      {/* Font Size */}
      <Section title={t('settings.fontSize')}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
          <span style={{ fontSize: 11, color: 'var(--text-muted)', minWidth: 30 }}>12</span>
          <input type="range" min={10} max={20} step={0.5} defaultValue={13}
            style={{ flex: 1, accentColor: 'var(--accent)' }}
            onChange={(e) => {
              const size = e.target.value;
              document.documentElement.style.fontSize = size + 'px';
              localStorage.setItem('icode.fontSize', size);
            }} />
          <span style={{ fontSize: 11, color: 'var(--text-muted)', minWidth: 30, textAlign: 'right' }}>20</span>
        </div>
      </Section>

      {/* Language */}
      <Section title={t('settings.language')}>
        <select style={selectStyle} defaultValue={store.language}
          onChange={(e) => store.setLanguage(e.target.value)}>
          <option value="zh-CN">{t('lang.zhCN')}</option>
          <option value="zh-TW">{t('lang.zhTW')}</option>
          <option value="en">{t('lang.en')}</option>
        </select>
      </Section>

      {/* Security Level */}
      <Section title={t('settings.securityLevel')} desc={t('settings.securityDesc')}>
        <select style={selectStyle} value={store.securityLevel}
          onChange={(e) => store.setSecurityLevel(e.target.value)}>
          <option value="local">🔒 {t('settings.secLocal')}</option>
          <option value="desensitize">🛡 {t('settings.secDesensitize')}</option>
          <option value="local-llm">💻 {t('settings.secLocalLLM')}</option>
          <option value="foreign-llm">🌐 {t('settings.secForeignLLM')}</option>
          <option value="unrestricted">⚠ {t('settings.secUnrestricted')}</option>
        </select>
        <div style={{ fontSize:11, color:'var(--text-muted)', marginTop:6 }}>
          <Shield size={10} style={{display:'inline',marginRight:4}} />
          {t('settings.currentLevel')} <b>{store.securityLevel === 'local' ? t('settings.localOnly') : store.securityLevel}</b>
        </div>
      </Section>

      {/* Permission Mode */}
      <Section title={t('settings.permissionMode')} desc={t('settings.permissionDesc')}>
        <div style={{ display:'flex', gap:6 }}>
          {[
            { v:'plan',  label: t('settings.modePlan') },
            { v:'ask',   label: t('settings.modeAgent') },
            { v:'auto',  label: t('settings.modeAuto') },
            { v:'yolo',  label: t('settings.modeYolo') },
          ].map(({v, label}) => {
            const sel = store.mode === v || (v === 'ask' && store.mode === 'agent');
            return (
              <button key={v} onClick={() => store.setMode(v)} style={{
                padding:'7px 14px', borderRadius:6, fontSize:11, fontWeight: sel ? 600 : 400,
                background: sel ? 'var(--accent-soft)' : 'var(--bg-primary)',
                border: sel ? '1.5px solid var(--accent)' : '1px solid var(--border-color)',
                color: sel ? 'var(--accent)' : 'var(--text-secondary)', cursor:'pointer',
                transition: 'all 0.12s',
              }}>{label}</button>
            );
          })}
        </div>
      </Section>

      {/* Voice Input Provider */}
      <VoiceSettings store={store} />
    </div>
  );
}

