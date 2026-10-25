import React, { useState, useEffect, useCallback } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import {
  Settings, Wrench, Check, Plus, Trash2, Layers, RefreshCw,
} from 'lucide-react';
import { Section, Field } from './primitives';
import { lbl, selectStyle, btnGhost, btnPrimary } from './settingsStyles';

// ═══════════════════════════════════════════════════════════════
// Page: MCP — full CRUD + test management
// ═══════════════════════════════════════════════════════════════

interface MCPServerView {
  name: string; type: string; command: string; args?: string[];
  url?: string; enabled: boolean; connected: boolean; tools: number;
  // The backend speaks snake_case (config.MCPServerCfg json tags).
  trust_mode?: string;
  has_headers?: boolean;
  supports_resources?: boolean;
  supports_prompts?: boolean;
}

// Add/edit form state (args kept as a raw string, split on save).
interface MCPFormState {
  name: string; type: string; command: string; args: string;
  url: string; enabled: boolean; token: string; hasToken: boolean;
}

// Payload sent to PUT /api/mcp.
interface MCPBody {
  name: string; type: string; command: string; enabled: boolean;
  args?: string[]; url?: string; headers?: Record<string, string>;
}

const NEWLINE = String.fromCharCode(10);

export function PageMCP({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  const [servers, setServers] = useState<MCPServerView[]>([]);
  const [loading, setLoading] = useState(true);
  const [editing, setEditing] = useState<string | null>(null);    // server name being edited
  const [adding, setAdding] = useState(false);
  const [testResult, setTestResult] = useState<{name:string; ok:boolean; tools?:string[]; error?:string} | null>(null);
  const [allTools, setAllTools] = useState<string[]>([]);
  // Resources/prompts are optional MCP capabilities, fetched on demand —
  // listing them costs a round-trip per server, so they stay off the poll path.
  const [caps, setCaps] = useState<{ name: string; resources: { uri: string; name?: string }[]; prompts: { name: string; description?: string }[] } | null>(null);
  const [capsFor, setCapsFor] = useState<string | null>(null);
  const [showTools, setShowTools] = useState(false);

  // Form state for add/edit
  const [form, setForm] = useState({ name:'', type:'stdio', command:'', args:'', url:'', enabled:true, token:'', hasToken:false });

  const api = (path: string, opts?: RequestInit) =>
    fetch(`${store.backendUrl}/api/mcp${path}`, { headers:{'Content-Type':'application/json'}, ...opts });

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const res = await api('');
      if (res.ok) setServers(await res.json());
    } catch {}
    setLoading(false);
  }, [store.backendUrl]);

  const loadTools = useCallback(async () => {
    try {
      const res = await api('/tools');
      if (res.ok) {
        const tools = await res.json();
        setAllTools(((tools as Array<{ name: string }>) || []).map(t => t.name));
      }
    } catch {}
  }, [store.backendUrl]);

  useEffect(() => { load(); loadTools(); }, [load, loadTools]);

  const resetForm = () => setForm({ name:'', type:'stdio', command:'', args:'', url:'', enabled:true, token:'', hasToken:false });

  const startAdd = () => { resetForm(); setAdding(true); setEditing(null); };

  const startEdit = (s: MCPServerView) => {
    setForm({ name:s.name, type:s.type, command:s.command, args:(s.args||[]).join(' '), url:s.url||'', enabled:s.enabled, token:'', hasToken:!!s.has_headers });
    setEditing(s.name); setAdding(false);
  };

  const doSave = async () => {
    const body: MCPBody = { name: form.name, type: form.type, command: form.command, enabled: form.enabled };
    if (form.args.trim()) body.args = form.args.trim().split(/\s+/);
    if (form.url.trim()) body.url = form.url.trim();
    // An empty box means "keep whatever is stored" — the backend never sends the
    // token back, so it cannot be prefilled.
    if (form.token.trim()) body.headers = { Authorization: form.token.trim() };
    try {
      await api('', { method:'PUT', body: JSON.stringify(body) });
      setAdding(false); setEditing(null); load(); loadTools();
    } catch (e) {
      alert(t('settings.mcpSaveFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const doDelete = async (name: string) => {
    if (!window.confirm(t('settings.deleteMcpConfirm', { name }))) return;
    try {
      await api('', { method:'DELETE', body: JSON.stringify({ name }) });
      load(); loadTools();
    } catch (e) {
      alert(t('settings.mcpDeleteFailed', { error: e instanceof Error ? e.message : String(e) }));
    }
  };

  const doCaps = async (name: string) => {
    if (capsFor === name) { setCaps(null); setCapsFor(null); return; }
    setCapsFor(name); setCaps(null);
    try {
      const res = await api(`/resources?name=${encodeURIComponent(name)}`);
      const data = await res.json();
      setCaps({ name, resources: data.resources || [], prompts: data.prompts || [] });
    } catch {
      setCaps({ name, resources: [], prompts: [] });
    }
  };

  const doTest = async (s: MCPServerView) => {
    const body: MCPBody = { name: s.name, type: s.type, command: s.command, enabled: true };
    if ((s.args||[]).length > 0) body.args = s.args;
    if (s.url) body.url = s.url;
    setTestResult(null);
    try {
      const res = await api('/test', { method:'POST', body: JSON.stringify(body) });
      const data = await res.json();
      setTestResult({ name: s.name, ok: data.ok, tools: data.tools, error: data.error });
    } catch (e) {
      setTestResult({ name: s.name, ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  };

  if (loading && servers.length === 0) {
    return <Section title={t('settings.mcpTitle')}><div style={{padding:16,textAlign:'center',fontSize:12,color:'var(--text-muted)'}}>{t('settings.loading')}</div></Section>;
  }

  return (
    <div style={{ display:'flex', flexDirection:'column', gap:12 }}>
      {/* Toolbar */}
      <div style={{ display:'flex', justifyContent:'space-between', alignItems:'center' }}>
        <Section title={t('settings.mcpTitle')} desc={t('settings.mcpDesc')}>
          <div style={{ fontSize: 10.5, color: 'var(--text-muted)', marginTop: -4 }}>
            {t('settings.serverCount', { count: servers.length })} · {t('settings.toolCount', { count: allTools.length })}
          </div>
        </Section>
        <div style={{ display:'flex', gap:6 }}>
          <button onClick={() => { setShowTools(!showTools); if(!showTools) loadTools(); }} style={btnGhost}>
            <Layers size={12} /> {t('settings.toolList')}
          </button>
          <button onClick={startAdd} style={{ ...btnPrimary, background: 'var(--accent)' }}>
            <Plus size={12} /> {t('settings.addServer')}
          </button>
        </div>
      </div>

      {/* Tools panel */}
      {showTools && (
        <div style={{ padding:12, background:'var(--bg-primary)', borderRadius:8, border:'1px solid var(--border-color)', fontSize:11, maxHeight:160, overflowY:'auto' }}>
          <div style={{ fontWeight:600, color:'var(--text-primary)', marginBottom:6 }}>{t('settings.discoveredTools')}</div>
          {allTools.length === 0
            ? <div style={{ color:'var(--text-muted)' }}>{t('settings.noTools')}</div>
            : allTools.map(t => <div key={t} style={{ padding:'3px 0', color:'var(--text-secondary)', fontFamily:'var(--font-mono)', fontSize:10 }}>{t}</div>)
          }
        </div>
      )}

      {/* Add form */}
      {adding && (
        <div style={{ padding:14, background:'var(--bg-primary)', borderRadius:10, border:'1px solid var(--accent)', animation:'fadeIn 0.12s' }}>
          <div style={{ fontSize:12, fontWeight:600, color:'var(--accent)', marginBottom:10 }}>{t('settings.newMcp')}</div>
          <MCPServerForm form={form} setForm={setForm} />
          <div style={{ display:'flex', gap:6, justifyContent:'flex-end', marginTop:10 }}>
            <button onClick={() => setAdding(false)} style={btnGhost}>{t('settings.cancel')}</button>
            <button onClick={doSave} disabled={!form.name || !form.command} style={{...btnPrimary, background:'var(--accent)', opacity:(!form.name||!form.command)?0.5:1}}>
              <Check size={12} /> {t('settings.saveMcp')}
            </button>
          </div>
        </div>
      )}

      {/* Server list */}
      {servers.length === 0 && !adding && (
        <div style={{ padding:24, textAlign:'center', color:'var(--text-muted)', fontSize:12 }}>
          <Wrench size={24} style={{ marginBottom:8, opacity:0.4 }} />
          <div>{t('settings.noMcp')}</div>
          <button onClick={startAdd} style={{ ...btnGhost, margin:'10px auto 0' }}><Plus size={12} /> {t('settings.addFirst')}</button>
        </div>
      )}

      {servers.map(s => {
        const isEditing = editing === s.name;
        const isTesting = testResult?.name === s.name;

        return (
          <div key={s.name} style={{
            background:'var(--bg-primary)', borderRadius:10,
            border: isEditing ? '1px solid var(--accent)' : '1px solid var(--border-color)',
            overflow:'hidden', transition:'border-color 0.15s',
          }}>
            {/* Header row */}
            <div style={{ display:'flex', alignItems:'center', gap:10, padding:'10px 14px' }}>
              <div style={{
                width:28, height:28, borderRadius:7,
                background: s.connected ? 'rgba(63,185,80,0.12)' : 'rgba(239,68,68,0.1)',
                border: `1px solid ${s.connected ? 'rgba(63,185,80,0.25)' : 'rgba(239,68,68,0.2)'}`,
                display:'flex', alignItems:'center', justifyContent:'center',
              }}>
                <Wrench size={13} color={s.connected ? 'var(--success)' : '#EF4444'} />
              </div>
              <div style={{ flex:1 }}>
                <div style={{ display:'flex', alignItems:'center', gap:6 }}>
                  <span style={{ fontSize:13, fontWeight:600, color:'var(--text-primary)' }}>{s.name}</span>
                  {s.connected
                    ? <span style={{ fontSize:9, padding:'1px 6px', borderRadius:4, background:'rgba(63,185,80,0.1)', color:'var(--success)' }}>{t('settings.connected')}</span>
                    : <span style={{ fontSize:9, padding:'1px 6px', borderRadius:4, background:'rgba(239,68,68,0.1)', color:'#EF4444' }}>{t('settings.disconnected')}</span>
                  }
                  {!s.enabled && <span style={{ fontSize:9, padding:'1px 6px', borderRadius:4, background:'rgba(255,159,67,0.1)', color:'#FF9F43' }}>{t('settings.disabled')}</span>}
                </div>
                <div style={{ fontSize:10, color:'var(--text-muted)', marginTop:2, fontFamily:'var(--font-mono)', whiteSpace:'nowrap', overflow:'hidden', textOverflow:'ellipsis' }}>
                  {s.command}{s.args?.length ? ' ' + s.args.join(' ') : ''}
                </div>
                <div style={{ fontSize:9.5, color:'var(--text-muted)', marginTop:1 }}>
                  {t('settings.toolCount', { count: s.tools })} · {s.type}
                </div>
              </div>
              {/* Actions */}
              <div style={{ display:'flex', gap:4, alignItems:'center' }}>
                {/* Pre-trust toggle */}
                <select
                  value={s.trust_mode || 'ask'}
                  onChange={async (e) => {
                    const mode = e.target.value;
                    try {
                      await api('/trust', { method:'PUT', body: JSON.stringify({ name: s.name, trust_mode: mode }) });
                      load();
                    } catch {}
                  }}
                  title={t('settings.trustMode')}
                  style={{
                    fontSize: 10, padding: '1px 4px', borderRadius: 4,
                    border: '1px solid var(--border-color)',
                    background: 'var(--bg-secondary)', color: 'var(--text-muted)',
                    cursor: 'pointer', maxWidth: 80,
                  }}>
                  <option value="ask">🔒 {t('settings.trustAll')}</option>
                  <option value="readonly">📖 {t('settings.trustReadonly')}</option>
                  <option value="all">🔓 {t('settings.trustFull')}</option>
                </select>

                {(s.supports_resources || s.supports_prompts) && (
                  <button onClick={() => doCaps(s.name)} title="查看资源 / 提示词" style={{
                    width:26, height:26, borderRadius:6, border:'1px solid var(--border-color)',
                    background: capsFor === s.name ? 'rgba(59,130,246,0.15)' : 'transparent',
                    color:'var(--text-muted)', cursor:'pointer',
                    display:'flex', alignItems:'center', justifyContent:'center', fontSize:11,
                  }}>≡</button>
                )}

                <button onClick={() => doTest(s)} title={t('settings.testConnection')} style={{
                  width:26, height:26, borderRadius:6, border:'1px solid var(--border-color)',
                  background:'transparent', color:'var(--text-muted)', cursor:'pointer',
                  display:'flex', alignItems:'center', justifyContent:'center',
                }}>
                  <RefreshCw size={11} />
                </button>
                <button onClick={() => startEdit(s)} title={t('settings.edit')} style={{
                  width:26, height:26, borderRadius:6, border:'1px solid var(--border-color)',
                  background: isEditing ? 'var(--accent-soft)' : 'transparent',
                  color: isEditing ? 'var(--accent)' : 'var(--text-muted)', cursor:'pointer',
                  display:'flex', alignItems:'center', justifyContent:'center',
                }}>
                  <Settings size={11} />
                </button>
                <button onClick={() => doDelete(s.name)} title={t('settings.delete')} style={{
                  width:26, height:26, borderRadius:6, border:'1px solid rgba(239,68,68,0.25)',
                  background:'transparent', color:'#EF4444', cursor:'pointer',
                  display:'flex', alignItems:'center', justifyContent:'center',
                }}>
                  <Trash2 size={11} />
                </button>
              </div>
            </div>

            {/* Resources / prompts (optional MCP capabilities) */}
            {capsFor === s.name && caps && (
              <div style={{ margin:'0 14px 10px', padding:'8px 12px', borderRadius:6, fontSize:11,
                background:'var(--bg-secondary)', border:'1px solid var(--border-color)',
                color:'var(--text-muted)', display:'flex', flexDirection:'column', gap:4 }}>
                <div>资源 {caps.resources.length} · 提示词 {caps.prompts.length}
                  <span style={{ cursor:'pointer', marginLeft:8, opacity:0.5 }} onClick={() => { setCaps(null); setCapsFor(null); }}>✕</span>
                </div>
                {caps.resources.length > 0 && (
                  <div style={{ fontFamily:'var(--font-mono)', whiteSpace:'pre-wrap' }}>
                    {caps.resources.map(r => r.uri).join(NEWLINE)}
                  </div>
                )}
                {caps.prompts.length > 0 && (
                  <div style={{ fontFamily:'var(--font-mono)', whiteSpace:'pre-wrap' }}>
                    {caps.prompts.map(pr => pr.name + (pr.description ? ' — ' + pr.description : '')).join(NEWLINE)}
                  </div>
                )}
                {caps.resources.length === 0 && caps.prompts.length === 0 && (
                  <div>该服务器未暴露资源或提示词。</div>
                )}
              </div>
            )}

            {/* Test result */}
            {isTesting && testResult && (
              <div style={{ margin:'0 14px 10px', padding:'8px 12px', borderRadius:6, fontSize:11,
                background: testResult.ok ? 'rgba(63,185,80,0.08)' : 'rgba(239,68,68,0.08)',
                border: `1px solid ${testResult.ok ? 'rgba(63,185,80,0.2)' : 'rgba(239,68,68,0.2)'}`,
                color: testResult.ok ? 'var(--success)' : '#EF4444',
              }}>
                {testResult.ok
                  ? <>✅ {t('settings.testSuccess')} · {t('settings.toolCount', { count: testResult.tools?.length || 0 })}：{testResult.tools?.join(', ') || t('settings.testNone')}</>
                  : <>❌ {t('settings.testFailed')}{testResult.error}</>
                }
                <span style={{ cursor:'pointer', marginLeft:8, opacity:0.5 }} onClick={() => setTestResult(null)}>✕</span>
              </div>
            )}

            {/* Edit form */}
            {isEditing && (
              <div style={{ padding:'0 14px 14px', animation:'fadeIn 0.12s' }}>
                <div style={{ height:1, background:'var(--border-color)', marginBottom:10 }} />
                <MCPServerForm form={form} setForm={setForm} />
                <div style={{ display:'flex', gap:6, justifyContent:'flex-end', marginTop:10 }}>
                  <button onClick={() => setEditing(null)} style={btnGhost}>{t('settings.cancel')}</button>
                  <button onClick={doSave} style={{...btnPrimary, background:'var(--accent)'}}>
                    <Check size={12} /> {t('settings.update')}
                  </button>
                </div>
              </div>
            )}
          </div>
        );
      })}
    </div>
  );
}

// MCP server form fields (shared by add & edit)
function MCPServerForm({ form, setForm }: { form: MCPFormState; setForm: (f: MCPFormState) => void }) {
  const { t } = useTranslation();
  const upd = (k: keyof MCPFormState, v: string | boolean) => setForm({ ...form, [k]: v });
  return (
    <div style={{ display:'flex', flexDirection:'column', gap:8 }}>
      <div style={{ display:'grid', gridTemplateColumns:'1fr 1fr', gap:8 }}>
        <Field label={t('settings.nameLabel')} placeholder="my-server" value={form.name}
          onChange={v => upd('name', v)} />
        <div>
          <label style={lbl}>{t('settings.typeLabel')}</label>
          <select style={selectStyle} value={form.type} onChange={e => upd('type', e.target.value)}>
            <option value="stdio">stdio</option>
            <option value="sse">SSE</option>
            <option value="http">Streamable HTTP</option>
          </select>
        </div>
      </div>
      <Field label={t('settings.commandLabel')} placeholder="npx" value={form.command}
        onChange={v => upd('command', v)} mono />
      <Field label={t('settings.argsLabel')} placeholder="-y @modelcontextprotocol/server-filesystem E:\" value={form.args}
        onChange={v => upd('args', v)} mono />
      {form.type !== 'stdio' && (
        <Field label="URL" placeholder="http://localhost:3000/mcp" value={form.url}
          onChange={v => upd('url', v)} />
      )}
      {form.type !== 'stdio' && (
        <Field
          label={t('settings.mcpTokenLabel')}
          placeholder={form.hasToken ? t('settings.mcpTokenPlaceholder') : 'Bearer <token>'}
          value={form.token}
          onChange={v => upd('token', v)}
          mono
        />
      )}
      <label style={{ display:'flex', alignItems:'center', gap:8, cursor:'pointer', fontSize:12 }}>
        <input type="checkbox" checked={form.enabled}
          onChange={e => upd('enabled', e.target.checked)} />
        {t('settings.enableLabel')}
      </label>
    </div>
  );
}

