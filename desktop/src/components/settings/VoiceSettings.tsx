import React, { useState, useEffect } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import {
  Settings, Key, Check, Info, AlertCircle,
} from 'lucide-react';
import { Section } from './primitives';
import { selectStyle, inputStyle, labelStyle } from './settingsStyles';

// ═══════════════════════════════════════════════════════════════
// Voice Input Settings Component
// ═══════════════════════════════════════════════════════════════

export function VoiceSettings({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  const [provider, setProvider] = useState<string>('zhipu');
  const [baiduApiKey, setBaiduApiKey] = useState('');
  const [baiduSecretKey, setBaiduSecretKey] = useState('');
  const [xfyunAppId, setXfyunAppId] = useState('');
  const [xfyunApiKey, setXfyunApiKey] = useState('');
  const [xfyunApiSecret, setXfyunApiSecret] = useState('');
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState('');

  // Load the current provider from the backend config on mount. Credentials
  // are deliberately NOT stored in localStorage (XSS-exfiltratable and a
  // second source of truth that drifts from the CLI's config.yaml): the
  // backend never echoes secrets back, so the key fields start empty and
  // blank inputs mean "keep the existing value".
  useEffect(() => {
    if (!store.backendUrl) return;
    fetch(`${store.backendUrl}/api/config`)
      .then((r) => (r.ok ? r.json() : null))
      .then((cfg) => {
        if (cfg?.voice?.provider) setProvider(cfg.voice.provider);
      })
      .catch(() => {});
  }, [store.backendUrl]);

  const doSave = async () => {
    setError('');
    if (!store.backendUrl) {
      setError(t('settings.voiceSaveError'));
      return;
    }
    try {
      const res = await fetch(`${store.backendUrl}/api/config`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          voice: {
            provider,
            baidu_api_key: baiduApiKey,
            baidu_secret_key: baiduSecretKey,
            xfyun_app_id: xfyunAppId,
            xfyun_api_key: xfyunApiKey,
            xfyun_api_secret: xfyunApiSecret,
          },
        }),
      });
      if (!res.ok) {
        // Surface the real failure instead of pretending the save succeeded.
        let detail = '';
        try {
          const body = await res.json();
          detail = body?.error || '';
        } catch {}
        setError(detail ? `${t('settings.voiceSaveError')}: ${detail}` : t('settings.voiceSaveError'));
        return;
      }
      setSaved(true);
      setTimeout(() => setSaved(false), 1500);
    } catch {
      setError(t('settings.voiceSaveError'));
    }
  };

  return (
    <Section title={t('settings.voiceInput')} desc={t('settings.voiceInputDesc')}>
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        {/* Provider selector */}
        <div>
          <label style={labelStyle}>{t('settings.voiceProvider')}</label>
          <select style={selectStyle} value={provider} onChange={(e) => setProvider(e.target.value)}>
            <option value="zhipu">智谱 GLM-ASR（默认）</option>
            <option value="baidu">百度短语音识别</option>
            <option value="xfyun">科大讯飞语音识别</option>
          </select>
        </div>

        {/* Baidu settings */}
        {provider === 'baidu' && (
          <>
            <div>
              <label style={labelStyle}>{t('settings.voiceBaiduApiKey')}</label>
              <input style={inputStyle} type="password" placeholder="百度 API Key"
                value={baiduApiKey} onChange={(e) => setBaiduApiKey(e.target.value)} />
            </div>
            <div>
              <label style={labelStyle}>{t('settings.voiceBaiduSecretKey')}</label>
              <input style={inputStyle} type="password" placeholder="百度 Secret Key"
                value={baiduSecretKey} onChange={(e) => setBaiduSecretKey(e.target.value)} />
            </div>
          </>
        )}

        {/* iFlytek settings */}
        {provider === 'xfyun' && (
          <>
            <div>
              <label style={labelStyle}>{t('settings.voiceXfyunAppId')}</label>
              <input style={inputStyle} type="password" placeholder="讯飞 App ID"
                value={xfyunAppId} onChange={(e) => setXfyunAppId(e.target.value)} />
            </div>
            <div>
              <label style={labelStyle}>{t('settings.voiceXfyunApiKey')}</label>
              <input style={inputStyle} type="password" placeholder="讯飞 API Key"
                value={xfyunApiKey} onChange={(e) => setXfyunApiKey(e.target.value)} />
            </div>
            <div>
              <label style={labelStyle}>{t('settings.voiceXfyunApiSecret')}</label>
              <input style={inputStyle} type="password" placeholder="讯飞 API Secret"
                value={xfyunApiSecret} onChange={(e) => setXfyunApiSecret(e.target.value)} />
            </div>
          </>
        )}

        {/* Save button */}
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginTop: 4 }}>
          <button onClick={doSave} style={{
            padding: '7px 18px', borderRadius: 6, fontSize: 12, fontWeight: 500,
            background: saved ? '#22c55e' : 'var(--accent)',
            color: '#fff', border: 'none', cursor: 'pointer',
            transition: 'all 0.15s',
          }}>
            {saved ? <><Check size={12} style={{ marginRight: 4 }} />{t('settings.saved')}</> : t('settings.saveVoice')}
          </button>
          {error && (
            <span style={{ fontSize: 11, color: '#ef4444', display: 'flex', alignItems: 'center', gap: 4 }}>
              <AlertCircle size={12} />{error}
            </span>
          )}
        </div>

        {/* Info */}
        <div style={{ fontSize: 11, color: 'var(--text-muted)', lineHeight: 1.6 }}>
          {provider === 'zhipu' && t('settings.voiceZhipuInfo')}
          {provider === 'baidu' && t('settings.voiceBaiduInfo')}
          {provider === 'xfyun' && t('settings.voiceXfyunInfo')}
        </div>
        <div style={{ fontSize: 11, color: 'var(--text-muted)', lineHeight: 1.6 }}>
          {t('settings.voiceBlankHint')}
        </div>
      </div>
    </Section>
  );
}

