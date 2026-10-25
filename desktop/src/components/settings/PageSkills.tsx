import React, { useState, useEffect } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import { Section } from './primitives';

// ═══════════════════════════════════════════════════════════════
// Page: Skills
// ═══════════════════════════════════════════════════════════════

interface SkillView {
  name: string;
  description?: string;
  triggers?: string[];
  enabled?: boolean;
}

interface MarketSkill {
  name: string;
  description?: string;
  category?: string; // coding | office | general — server groups the market by it
  triggers?: string[];
  installed?: boolean;
}

interface ConnectorView {
  name: string;
  connected?: boolean;
}

export function PageSkills() {
  const { t } = useTranslation();
  const store = useAppStore();
  const [skills, setSkills] = useState<SkillView[]>([]);
  const [connectors, setConnectors] = useState<ConnectorView[]>([]);
  const [mem, setMem] = useState('');
  const [loadingSkills, setLoadingSkills] = useState(true);
  const [memSaved, setMemSaved] = useState(false);
  const [memLoading, setMemLoading] = useState(true);

  // Market state
  const [tab, setTab] = useState<'installed' | 'market'>('installed');
  const [market, setMarket] = useState<MarketSkill[]>([]);
  const [loadingMarket, setLoadingMarket] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [importPath, setImportPath] = useState('');
  const [importMsg, setImportMsg] = useState('');

  const loadMarket = async () => {
    if (!store.backendUrl) return;
    setLoadingMarket(true);
    try {
      const r = await fetch(`${store.backendUrl}/api/skills/market`);
      if (r.ok) { const d = await r.json(); setMarket(d.market || []); }
    } catch {}
    setLoadingMarket(false);
  };

  const installSkill = async (name: string) => {
    if (!store.backendUrl) return;
    setBusy(name);
    try {
      const r = await fetch(`${store.backendUrl}/api/skills/market/install`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name }),
      });
      if (r.ok) {
        setMarket((prev) => prev.map((m) => m.name === name ? { ...m, installed: true } : m));
        const sk = await fetch(`${store.backendUrl}/api/skills`);
        if (sk.ok) { const d = await sk.json(); setSkills(d.skills || []); }
      }
    } catch {}
    setBusy(null);
  };

  const uninstallSkill = async (name: string) => {
    if (!store.backendUrl) return;
    if (!confirm(t('settings.skillMarket.uninstallConfirm'))) return;
    setBusy(name);
    try {
      const r = await fetch(`${store.backendUrl}/api/skills/market/${encodeURIComponent(name)}`, { method: 'DELETE' });
      if (r.ok) {
        setMarket((prev) => prev.map((m) => m.name === name ? { ...m, installed: false } : m));
        const sk = await fetch(`${store.backendUrl}/api/skills`);
        if (sk.ok) { const d = await sk.json(); setSkills(d.skills || []); }
      }
    } catch {}
    setBusy(null);
  };

  const importSkill = async () => {
    if (!store.backendUrl || !importPath.trim()) return;
    setImportMsg('');
    try {
      const r = await fetch(`${store.backendUrl}/api/skills/import`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: importPath.trim() }),
      });
      const d = await r.json().catch(() => ({} as Record<string, unknown>));
      if (r.ok) {
        setImportMsg(t('settings.skillMarket.importDone'));
        setImportPath('');
        const sk = await fetch(`${store.backendUrl}/api/skills`);
        if (sk.ok) { const d2 = await sk.json(); setSkills(d2.skills || []); }
        await loadMarket();
      } else {
        setImportMsg(t('settings.skillMarket.importFailed') + (d.error || 'unknown'));
      }
    } catch (e) {
      setImportMsg(t('settings.skillMarket.importFailed') + (e instanceof Error ? e.message : 'unknown'));
    }
  };

  useEffect(() => {
    const load = async () => {
      setLoadingSkills(true);
      try {
        if (store.backendUrl) {
          const r = await fetch(`${store.backendUrl}/api/skills`);
          if (r.ok) { const d = await r.json(); setSkills(d.skills || []); }
        }
      } catch {}
      setLoadingSkills(false);
      try {
        if (store.backendUrl) {
          const r = await fetch(`${store.backendUrl}/api/mcp`);
          if (r.ok) setConnectors(await r.json());
        }
      } catch {}
      try {
        if (store.backendUrl) {
          const r = await fetch(`${store.backendUrl}/api/memory/icode`);
          if (r.ok) { const d = await r.json(); setMem(d.content || ''); }
        }
      } catch {}
      setMemLoading(false);
      await loadMarket();
    };
    load();
  }, [store.backendUrl]);

  const toggleSkill = async (name: string, enable: boolean) => {
    if (!store.backendUrl) return;
    const method = enable ? 'POST' : 'DELETE';
    try {
      await fetch(`${store.backendUrl}/api/skills/${encodeURIComponent(name)}/enable`, { method });
      setSkills((prev) => prev.map((s) => s.name === name ? { ...s, enabled: enable } : s));
    } catch {}
  };

  const saveMem = async () => {
    if (!store.backendUrl) return;
    try {
      await fetch(`${store.backendUrl}/api/memory/icode`, {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: mem }),
      });
      setMemSaved(true);
      setTimeout(() => setMemSaved(false), 1500);
    } catch {}
  };

  const cardStyle = {
    display:'flex', alignItems:'center', justifyContent:'space-between', gap:10,
    background:'var(--bg-primary)', borderRadius:8, border:'1px solid var(--border-color)', padding:'10px 12px',
  };
  const chipStyle = {
    fontSize:11, padding:'4px 10px', borderRadius:6, border:'1px solid var(--border-color)',
    background:'var(--bg-primary)', color:'var(--text-primary)', display:'inline-flex', alignItems:'center', gap:6,
  };

  return (
    <div style={{ display:'flex', flexDirection:'column', gap:18 }}>
      <Section title={t('settings.skillMarket.title')} desc={t('settings.skillMarket.desc')}>
        <div style={{ display: 'flex', gap: 8, marginBottom: 12 }}>
          <button onClick={() => setTab('installed')} style={{ padding: '6px 14px', borderRadius: 6, fontSize: 12, cursor: 'pointer', border: '1px solid ' + (tab === 'installed' ? 'var(--accent)' : 'var(--border-color)'), background: tab === 'installed' ? 'var(--accent)' : 'transparent', color: tab === 'installed' ? '#fff' : 'var(--text-primary)' }}>{t('settings.skillMarket.tabInstalled')}</button>
          <button onClick={() => setTab('market')} style={{ padding: '6px 14px', borderRadius: 6, fontSize: 12, cursor: 'pointer', border: '1px solid ' + (tab === 'market' ? 'var(--accent)' : 'var(--border-color)'), background: tab === 'market' ? 'var(--accent)' : 'transparent', color: tab === 'market' ? '#fff' : 'var(--text-primary)' }}>{t('settings.skillMarket.tabMarket')}</button>
        </div>

        {tab === 'installed' ? (
          loadingSkills ? (
            <div style={{ padding: 16, textAlign: 'center', color: 'var(--text-muted)', fontSize: 12 }}>{t('settings.loading')}</div>
          ) : skills.length === 0 ? (
            <div style={{ padding: 16, textAlign: 'center', color: 'var(--text-muted)', fontSize: 12 }}>未安装技能</div>
          ) : (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
              {skills.map((s) => (
                <div key={s.name} style={cardStyle}>
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-primary)' }}>{s.name}</div>
                    <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 1 }}>{s.description || '（无描述）'}</div>
                    {s.triggers && s.triggers.length > 0 && (
                      <div style={{ fontSize: 10, color: 'var(--text-muted)', marginTop: 2 }}>触发词：{s.triggers.join('、')}</div>
                    )}
                  </div>
                  <label style={{ display: 'inline-flex', alignItems: 'center', gap: 6, cursor: 'pointer', flexShrink: 0 }}>
                    <span style={{ fontSize: 10, color: s.enabled ? 'var(--success)' : 'var(--text-muted)' }}>{s.enabled ? '启用' : '已禁用'}</span>
                    <input type="checkbox" checked={!!s.enabled} onChange={(e) => toggleSkill(s.name, e.target.checked)} />
                  </label>
                </div>
              ))}
            </div>
          )
        ) : (
          loadingMarket ? (
            <div style={{ padding: 16, textAlign: 'center', color: 'var(--text-muted)', fontSize: 12 }}>{t('settings.loading')}</div>
          ) : market.length === 0 ? (
            <div style={{ padding: 16, textAlign: 'center', color: 'var(--text-muted)', fontSize: 12 }}>市场为空</div>
          ) : (
            (() => {
              // Group by category (coding / office / general), mirroring the
              // standalone market page.
              const catOrder = ['coding', 'office', 'general'];
              const catLabel = (c: string) =>
                c === 'coding' ? t('settings.skillMarket.catCoding')
                  : c === 'office' ? t('settings.skillMarket.catOffice')
                    : t('settings.skillMarket.catGeneral');
              const grouped = catOrder
                .map((cat) => ({ cat, items: market.filter((m) => (m.category || 'general') === cat) }))
                .filter((g) => g.items.length > 0);
              return (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
              {grouped.map((g) => (
                <div key={g.cat} style={{ display: 'flex', flexDirection: 'column', gap: 8 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <span style={{ fontSize: 11, fontWeight: 700, color: 'var(--text-primary)', letterSpacing: '0.04em', textTransform: 'uppercase' }}>{catLabel(g.cat)}</span>
                    <span style={{ fontSize: 10, color: 'var(--text-muted)' }}>{g.items.length}</span>
                    <div style={{ flex: 1, height: '0.5px', background: 'var(--border-color)' }} />
                  </div>
                  {g.items.map((m) => (
                <div key={m.name} style={cardStyle}>
                  <div style={{ minWidth: 0 }}>
                    <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-primary)' }}>{m.name}</div>
                    <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 1 }}>{m.description || '（无描述）'}</div>
                    {m.triggers && m.triggers.length > 0 && (
                      <div style={{ fontSize: 10, color: 'var(--text-muted)', marginTop: 2 }}>触发词：{m.triggers.join('、')}</div>
                    )}
                  </div>
                  <button
                    disabled={busy === m.name}
                    onClick={() => m.installed ? uninstallSkill(m.name) : installSkill(m.name)}
                    style={{
                      flexShrink: 0, padding: '6px 14px', borderRadius: 6, fontSize: 11,
                      cursor: busy === m.name ? 'default' : 'pointer',
                      border: '1px solid ' + (m.installed ? 'var(--border-color)' : 'var(--accent)'),
                      background: m.installed ? 'transparent' : 'var(--accent)',
                      color: m.installed ? 'var(--text-primary)' : '#fff',
                    }}
                  >
                    {busy === m.name ? t('settings.skillMarket.loading') : m.installed ? t('settings.skillMarket.uninstall') : t('settings.skillMarket.install')}
                  </button>
                </div>
                  ))}
                </div>
              ))}
            </div>
              );
            })()
          )
        )}

        <div style={{ marginTop: 14, paddingTop: 14, borderTop: '1px solid var(--border-color)' }}>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--text-primary)', marginBottom: 6 }}>{t('settings.skillMarket.importTitle')}</div>
          <div style={{ display: 'flex', gap: 8 }}>
            <input
              value={importPath}
              onChange={(e) => setImportPath(e.target.value)}
              placeholder={t('settings.skillMarket.importPlaceholder')}
              style={{ flex: 1, padding: '7px 10px', borderRadius: 6, border: '1px solid var(--border-color)', background: 'var(--bg-primary)', color: 'var(--text-primary)', fontSize: 12, outline: 'none' }}
            />
            <button onClick={importSkill} style={{ padding: '6px 16px', borderRadius: 6, background: 'var(--accent)', border: 'none', color: '#fff', cursor: 'pointer', fontSize: 11 }}>{t('settings.skillMarket.importBtn')}</button>
          </div>
          {importMsg && (
            <div style={{ fontSize: 11, color: importMsg.startsWith(t('settings.skillMarket.importFailed')) ? '#e5484d' : 'var(--success)', marginTop: 6 }}>{importMsg}</div>
          )}
        </div>
      </Section>

      <Section title="连接器 (Connectors)" desc="通过 MCP 接入的外部工具源；WorkBuddy 的 mcp.json 会在启动时自动导入。">
        {connectors.length === 0 ? (
          <div style={{padding:16,textAlign:'center',color:'var(--text-muted)',fontSize:12}}>无连接器</div>
        ) : (
          <div style={{display:'flex',flexWrap:'wrap',gap:8}}>
            {connectors.map((c) => (
              <span key={c.name} style={chipStyle}>
                {c.name}
                <span style={{fontSize:9,color:c.connected?'var(--success)':'var(--text-muted)'}}>
                  {c.connected ? '已连接' : '未连接'}
                </span>
              </span>
            ))}
          </div>
        )}
      </Section>

      <Section title={t('settings.memoryTitle')} desc={t('settings.memoryDesc')}>
        <div style={{ fontSize:10, color:'var(--text-muted)', marginTop:-4 }}>
          {t('settings.memoryHint')}
        </div>
        {memLoading ? (
          <div style={{padding:16,textAlign:'center',color:'var(--text-muted)',fontSize:12}}>{t('settings.loading')}</div>
        ) : (
          <>
            <textarea
              value={mem}
              onChange={(e) => setMem(e.target.value)}
              style={{
                width:'100%', minHeight:160, padding:12, borderRadius:8,
                border:'1px solid var(--border-color)',
                background:'var(--bg-primary)', color:'var(--text-primary)',
                fontSize:12, fontFamily:'var(--font-mono)',
                resize:'vertical', outline:'none', lineHeight:1.6, marginTop:8,
              }}
            />
            <div style={{ display:'flex', justifyContent:'flex-end', marginTop:8 }}>
              <button onClick={saveMem} style={{
                padding:'6px 16px', borderRadius:6,
                background: memSaved ? 'var(--success)' : 'var(--accent)',
                border:'none', color:'#fff', cursor:'pointer', fontSize:11, fontWeight:500,
              }}>
                {memSaved ? '✓ ' + t('settings.saved') : t('settings.saveMemory')}
              </button>
            </div>
          </>
        )}
      </Section>
    </div>
  );
}

