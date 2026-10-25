import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import {
  Settings, Cpu, ChevronDown, Check, Plus, Trash2, RefreshCw, AlertCircle, Download, ListChecks,
} from 'lucide-react';
import { useModelFetch } from '../../lib/useModelFetch';
import { ModelFetchPanel } from '../ModelFetchPanel';
import { ModelFetchAllBar } from '../ModelFetchAllBar';
import { AddModelModal } from '../AddModelModal';
import { Field } from './primitives';
import { pc, lbl, btnGhost, btnPrimary } from './settingsStyles';

// ═══════════════════════════════════════════════════════════════
// Page: Models — Provider groups, collapsible, one-at-a-time
// ═══════════════════════════════════════════════════════════════

export function PageModels({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  const models = store.models;
  const providers = Array.from(new Set(models.map(m => m.provider)));
  const [expanded, setExpanded] = useState<string | null>(null);
  const [editingModel, setEditingModel] = useState<string | null>(null);

  // Per-model edit state
  const [editData, setEditData] = useState<Record<string,{ apiKey:string; apiBase:string; temp:number; maxToks:number }>>({});
  const [saved, setSaved] = useState<Record<string,boolean>>({});

  // Live model discovery ("获取模型") — shared with the standalone model page.
  const mf = useModelFetch(store.backendUrl);

  // Hand-adding a model to a specific vendor.
  const [addFor, setAddFor] = useState<string | null>(null);

  const doFetchModels = (provider: string) =>
    mf.fetchModels(provider, () => { setExpanded(provider); setEditingModel(null); });

  const toggleProvider = (p: string) => {
    setExpanded(prev => prev === p ? null : p);
    setEditingModel(null);
  };

  const startEdit = (modelId: string) => {
    setEditingModel(prev => prev === modelId ? null : modelId);
    if (!editData[modelId]) {
      setEditData(prev => ({
        ...prev,
        [modelId]: { apiKey:'', apiBase:'', temp:0.7, maxToks:4096 },
      }));
    }
  };

  const updateField = (modelId: string, field: string, value: string | number) => {
    setEditData(prev => ({
      ...prev,
      [modelId]: { ...(prev[modelId] || { apiKey:'', apiBase:'', temp:0.7, maxToks:4096 }), [field]:value },
    }));
  };

  const doSave = async (modelId: string) => {
    const data = editData[modelId];
    const prov = models.find(m => m.id === modelId)?.provider || '';
    if (!data || !store.backendUrl || !prov) return;
    try {
      await fetch(`${store.backendUrl}/api/config/key`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ provider: prov, api_key: data.apiKey, api_base: data.apiBase }),
      });
    } catch {}
    setSaved(prev => ({ ...prev, [modelId]: true }));
    setTimeout(() => setSaved(prev => ({ ...prev, [modelId]: false })), 1500);
    setEditingModel(null);
    await store.refreshModels();
  };

  const doDeleteKey = async (modelId: string) => {
    const prov = models.find(m => m.id === modelId)?.provider || '';
    if (store.backendUrl && prov) {
      try {
        await fetch(`${store.backendUrl}/api/config/key`, {
          method: 'DELETE',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ provider: prov }),
        });
      } catch {}
    }
    updateField(modelId, 'apiKey', '');
    updateField(modelId, 'apiBase', '');
    setSaved(prev => ({ ...prev, [modelId]: true }));
    setTimeout(() => setSaved(prev => ({ ...prev, [modelId]: false })), 1000);
  };

  return (
    <div style={{ display:'flex', flexDirection:'column', gap:8 }}>
      {providers.map(provider => {
        const pModels = models.filter(m => m.provider === provider);
        const isOpen = expanded === provider;
        const color = pc[provider] || '#6366F1';
        const hasKeyConfigured = editData[pModels[0]?.id]?.apiKey;
        const vm = mf.meta[provider];
        const busy = mf.fetching === provider;

        return (
          <div key={provider} style={{
            background: 'var(--bg-primary)', borderRadius: 10,
            border: isOpen ? `1px solid ${color}40` : '1px solid var(--border-color)',
            overflow: 'hidden',
            transition: 'border-color 0.15s',
          }}>
            {/* Provider header — Reasonix card-head pattern */}
            <div onClick={() => toggleProvider(provider)} style={{
              display: 'flex', alignItems: 'center', gap: 10,
              padding: '12px 16px', cursor: 'pointer', userSelect: 'none',
            }}>
              <div style={{
                width: 30, height: 30, borderRadius: 7,
                background: `${color}16`, border: `1px solid ${color}30`,
                display: 'flex', alignItems: 'center', justifyContent: 'center',
              }}>
                <Cpu size={15} color={color} />
              </div>
              <div style={{ flex: 1 }}>
                <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-primary)' }}>
                  {provider}
                </div>
                <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>
                  {t('models.modelsCount', { count: pModels.length })} · {hasKeyConfigured ? t('models.configured') : t('models.clickConfig')}
                </div>
              </div>
              {vm?.filtered && (
                <span title={t('models.filteredHint')} style={{
                  fontSize: 9, padding: '2px 6px', borderRadius: 4,
                  background: `${color}14`, color, fontWeight: 500,
                  display: 'flex', alignItems: 'center', gap: 3,
                }}>
                  <ListChecks size={9} />
                  {t('models.enabledOf', { enabled: vm.enabled, total: vm.models })}
                </span>
              )}
              {hasKeyConfigured && <span style={{
                fontSize: 9, padding: '2px 6px', borderRadius: 4, background: 'rgba(63,185,80,0.12)', color: 'var(--success)',
              }}>
                <Check size={10} style={{display:'inline',marginRight:2}} />{t('settings.connected')}
              </span>}
              {/* Live catalogue pull — the vendor knows what the key can use,
                  the built-in list is only a snapshot from build time. */}
              <button
                onClick={(e) => { e.stopPropagation(); doFetchModels(provider); }}
                disabled={busy}
                title={t('models.fetchHint')}
                style={{
                  ...btnGhost, fontSize: 10.5, padding: '4px 9px', gap: 4,
                  color: (busy || mf.panel === provider) ? color : 'var(--text-secondary)',
                  borderColor: (busy || mf.panel === provider) ? `${color}60` : 'var(--border-color)',
                  background: mf.panel === provider ? `${color}14` : 'transparent',
                  cursor: busy ? 'wait' : 'pointer',
                }}>
                {busy
                  ? <RefreshCw size={11} style={{ animation: 'spin 1s linear infinite' }} />
                  : <Download size={11} />}
                {busy ? t('models.fetching') : t('models.fetchModels')}
              </button>
              <ChevronDown size={14} color="var(--text-muted)" style={{
                transform: isOpen ? 'rotate(180deg)' : 'rotate(0deg)',
                transition: 'transform 0.2s ease',
              }} />
            </div>

            {/* Expanded model list — Reasonix mcard pattern */}
            {isOpen && (
              <div style={{ padding: '0 16px 16px', display: 'flex', flexDirection: 'column', gap: 6, animation: 'slideUp 0.15s ease' }}>
                {/* Errors that have no panel to live in (fetch failed, etc.). */}
                {mf.error[provider] && !mf.panel && (
                  <div style={{
                    display: 'flex', alignItems: 'center', gap: 6,
                    padding: '6px 10px', borderRadius: 6, marginBottom: 4,
                    background: 'var(--error-soft)', border: '1px solid var(--error)',
                    color: 'var(--error)', fontSize: 10.5,
                  }}>
                    <AlertCircle size={12} style={{ flexShrink: 0 }} />
                    <span style={{ flex: 1 }}>{mf.error[provider]}</span>
                  </div>
                )}

                {/* Live-fetch checklist */}
                <ModelFetchPanel provider={provider} color={color} mf={mf}
                  onApplied={() => store.refreshModels()} />

                {/* Add a model under this vendor */}
                <button
                  onClick={(e) => { e.stopPropagation(); setAddFor(provider); }}
                  style={{
                    ...btnGhost, alignSelf: 'flex-start', fontSize: 10.5, padding: '4px 10px',
                    border: `1px dashed ${color}50`, color,
                  }}>
                  <Plus size={11} /> {t('models.addModelTo', { provider })}
                </button>

                {pModels.map(model => {
                  const ed = editData[model.id];
                  const isEditing = editingModel === model.id;
                  const isSaved = saved[model.id];
                  const isSelected = store.selectedModel === model.id;

                  return (
                    <div key={model.id} style={{
                      padding: '10px 14px', borderRadius: 8,
                      background: isSelected ? `${color}0C` : 'var(--bg-secondary)',
                      border: isSelected ? `1px solid ${color}30` : '1px solid transparent',
                      borderLeft: isSelected ? `3px solid ${color}` : '3px solid transparent',
                      transition: 'all 0.12s',
                    }}>
                      {/* Model row */}
                      <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
                        <div onClick={() => store.setSelectedModel(model.id)}
                          style={{ display: 'flex', alignItems: 'center', gap: 8, flex: 1, cursor: 'pointer' }}>
                          <div style={{
                            width: 14, height: 14, borderRadius: '50%',
                            border: isSelected ? `2px solid ${color}` : '2px solid var(--border-color)',
                            background: isSelected ? color : 'transparent',
                            flexShrink: 0, display: 'flex', alignItems: 'center', justifyContent: 'center',
                          }}>
                            {isSelected && <Check size={8} color="#fff" />}
                          </div>
                          <div>
                            <div style={{ fontSize: 12.5, fontWeight: isSelected ? 600 : 400, color: 'var(--text-primary)' }}>
                              {model.name}
                            </div>
                            <div style={{ fontSize: 9.5, color: 'var(--text-muted)' }}>{model.id}</div>
                          </div>
                        </div>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                          {model.plan && (
                            <span style={{
                              fontSize: 9, padding: '2px 6px', borderRadius: 4,
                              background: `${color}14`, color, fontWeight: 500,
                            }}>{model.plan}</span>
                          )}
                          <button onClick={() => startEdit(model.id)} style={{
                            width: 26, height: 26, borderRadius: 6, border: '1px solid var(--border-color)',
                            background: isEditing ? `${color}18` : 'transparent',
                            color: isEditing ? color : 'var(--text-muted)',
                            cursor: 'pointer', display: 'flex', alignItems: 'center', justifyContent: 'center',
                          }}>
                            <Settings size={12} />
                          </button>
                        </div>
                      </div>

                      {/* Edit form — Reasonix expand pattern (conditional render) */}
                      {isEditing && (
                        <div style={{ marginTop: 12, display:'flex', flexDirection:'column', gap: 10, animation: 'fadeIn 0.15s ease' }}>
                          <div style={{ display:'grid', gridTemplateColumns:'1fr 1fr', gap:10 }}>
                            <Field label={t('settings.apiKey')} type="password" placeholder="sk-..."
                              value={ed?.apiKey || ''}
                              onChange={v => updateField(model.id, 'apiKey', v)} />
                            <Field label={t('settings.baseUrl')} placeholder={t('settings.defaultEndpoint')}
                              value={ed?.apiBase || ''}
                              onChange={v => updateField(model.id, 'apiBase', v)} />
                          </div>
                          <div style={{ display:'grid', gridTemplateColumns:'1fr 1fr', gap:10 }}>
                            <div>
                              <label style={lbl}>{t('settings.temperature')} {ed?.temp?.toFixed(1) ?? '0.7'}</label>
                              <input type="range" min={0} max={2} step={0.1}
                                value={ed?.temp ?? 0.7}
                                onChange={e => updateField(model.id, 'temp', parseFloat(e.target.value))}
                                style={{ width: '100%', accentColor: color }} />
                            </div>
                            <div>
                              <label style={lbl}>{t('settings.maxTokens')} {(ed?.maxToks && ed.maxToks >= 1000) ? `${(ed.maxToks/1000).toFixed(1)}K` : ed?.maxToks ?? '4K'}</label>
                              <input type="range" min={256} max={128000} step={256}
                                value={ed?.maxToks ?? 4096}
                                onChange={e => updateField(model.id, 'maxToks', parseInt(e.target.value))}
                                style={{ width: '100%', accentColor: color }} />
                            </div>
                          </div>

                          {/* Actions */}
                          <div style={{ display:'flex', gap:6, justifyContent:'flex-end' }}>
                            <button onClick={() => doDeleteKey(model.id)} style={btnGhost}>
                              <Trash2 size={11} /> {t('settings.clear')}
                            </button>
                            <button onClick={() => setEditingModel(null)} style={btnGhost}>{t('settings.cancel')}</button>
                            <button onClick={() => doSave(model.id)} style={{
                              ...btnPrimary, background: isSaved ? 'var(--success)' : color,
                            }}>
                              {isSaved ? <><Check size={12} /> {t('settings.saved')}</> : t('settings.save')}
                            </button>
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}

      {/* Refresh + sweep-all */}
      <div style={{ display:'flex', justifyContent:'center', alignItems:'center', gap: 8, marginTop: 4, flexWrap: 'wrap' }}>
        <button onClick={() => store.refreshModels()} style={{
          ...btnGhost, fontSize: 11, padding: '6px 14px',
        }}>
          <RefreshCw size={12} /> {t('settings.refreshModels')}
        </button>
        <ModelFetchAllBar mf={mf} providers={Object.keys(mf.meta)} />
      </div>

      {/* Add-model dialog, locked to the vendor whose card was expanded. */}
      <AddModelModal
        open={addFor !== null}
        presetProvider={addFor || undefined}
        onClose={() => setAddFor(null)}
        onSubmit={async (payload) => {
          const err = await store.addCustomModel({
            id: payload.id,
            name: payload.name,
            provider: payload.provider,
            plan: 'Custom',
            contextWindow: payload.contextWindow,
            maxOutputTokens: payload.maxOutputTokens,
          });
          if (!err) await mf.loadMeta();
          return err;
        }}
      />
    </div>
  );
}

