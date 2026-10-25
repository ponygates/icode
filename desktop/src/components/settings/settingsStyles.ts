import type React from 'react';

// Shared look for every settings page: colours, layout shells and the small
// control styles. Kept as plain objects (not a className set) because the
// settings modal is still styled inline like the rest of the app.

export const pc: Record<string,string> = {
  deepseek:'#4F46E5', zhipu:'#7C3AED', kimi:'#0891B2',
  openrouter:'#F59E0B', volcengine:'#3B82F6', tencent:'#06B6D4',
  huawei:'#EF4444', scnet:'#10B981', nvidia:'#84CC16',
  anthropic:'#D97706', sensenova:'#EC4899', agnes:'#8B5CF6',
};

// ═══════════════════════════════════════════════════════════════
// Styles
// ═══════════════════════════════════════════════════════════════

export const maskStyle: React.CSSProperties = {
  position: 'fixed', inset: 0, zIndex: 2000,
  display: 'flex', alignItems: 'center', justifyContent: 'center',
  background: 'rgba(0,0,0,0.6)', backdropFilter: 'blur(6px)',
  animation: 'fadeIn 0.12s ease',
};

export const modalStyle: React.CSSProperties = {
  width: 720, height: 520, maxWidth: '92vw', maxHeight: '88vh',
  background: 'var(--bg-secondary)', borderRadius: 16,
  border: '1px solid var(--border-color)',
  boxShadow: '0 24px 64px rgba(0,0,0,0.5)',
  display: 'flex', overflow: 'hidden',
};

export const sideStyle: React.CSSProperties = {
  width: 170, flexShrink: 0,
  background: 'var(--bg-primary)', borderRight: '1px solid var(--border-color)',
  overflowY: 'auto', paddingBottom: 16,
};

export const mainStyle: React.CSSProperties = {
  flex: 1, display: 'flex', flexDirection: 'column', overflow: 'hidden',
};

export const headStyle: React.CSSProperties = {
  display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between',
  padding: '20px 24px 16px', borderBottom: '1px solid var(--border-color)',
};

export const bodyStyle: React.CSSProperties = {
  flex: 1, overflowY: 'auto', padding: '20px 24px 24px',
};

export const closeBtn: React.CSSProperties = {
  background: 'none', border: 'none', color: 'var(--text-muted)',
  cursor: 'pointer', padding: 4, borderRadius: 6, flexShrink: 0,
};

export const lbl: React.CSSProperties = {
  fontSize: 10.5, color: 'var(--text-muted)', display: 'block', marginBottom: 3, fontWeight: 500,
};

export const selectStyle: React.CSSProperties = {
  width: '100%', padding: '8px 12px', fontSize: 12, borderRadius: 7,
  border: '1px solid var(--border-color)', background: 'var(--bg-primary)',
  color: 'var(--text-primary)', outline: 'none',
};

export const btnGhost: React.CSSProperties = {
  padding: '6px 14px', borderRadius: 6, cursor: 'pointer', fontSize: 11,
  background: 'transparent', border: '1px solid var(--border-color)',
  color: 'var(--text-secondary)', fontWeight: 500,
  display: 'flex', alignItems: 'center', gap: 5,
};

export const btnPrimary: React.CSSProperties = {
  padding: '6px 16px', borderRadius: 6, cursor: 'pointer', fontSize: 11,
  border: 'none', color: '#fff', fontWeight: 600,
  display: 'flex', alignItems: 'center', gap: 5,
};

export const kbdStyle: React.CSSProperties = {
  display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
  minWidth: 24, height: 22, padding: '0 6px', borderRadius: 4,
  background: 'var(--bg-primary)', border: '1px solid var(--border-color)',
  fontSize: 11, fontFamily: 'monospace', color: 'var(--text-secondary)',
};
export const plusStyle: React.CSSProperties = { color: 'var(--text-muted)', fontSize: 12, margin: '0 2px' };

// Input styles used by VoiceSettings
export const sliderStyle: React.CSSProperties = {
  flex: 1,
  cursor: 'pointer',
};

export const inputStyle: React.CSSProperties = {
  width: '100%', padding: '8px 12px', borderRadius: 6, fontSize: 12,
  background: 'var(--bg-primary)', border: '1px solid var(--border-color)',
  color: 'var(--text-primary)', outline: 'none', boxSizing: 'border-box',
};
export const labelStyle: React.CSSProperties = {
  display: 'block', fontSize: 11, fontWeight: 500, color: 'var(--text-secondary)',
  marginBottom: 4,
};
