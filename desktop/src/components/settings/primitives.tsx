import React from 'react';
import { lbl } from './settingsStyles';

// ═══════════════════════════════════════════════════════════════
// Reusable Components
// ═══════════════════════════════════════════════════════════════

export function Section({ title, desc, children }: { title: string; desc?: string; children: React.ReactNode }) {
  return (
    <div>
      <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--text-secondary)', textTransform: 'uppercase', letterSpacing: '0.04em', marginBottom: desc ? 2 : 8 }}>
        {title}
      </div>
      {desc && <div style={{ fontSize: 10.5, color: 'var(--text-muted)', marginBottom: 8, lineHeight: 1.5 }}>{desc}</div>}
      {children}
    </div>
  );
}

export function Field({ label, type, placeholder, value, onChange, mono }: { label: string; type?: string; placeholder?: string; value: string; onChange: (v:string) => void; mono?: boolean }) {
  return (
    <div>
      <label style={lbl}>{label}</label>
      <input type={type || 'text'} placeholder={placeholder} value={value}
        onChange={(e) => onChange(e.target.value)}
        style={{
          width: '100%', boxSizing: 'border-box', padding: '7px 10px', fontSize: 12,
          borderRadius: 6, border: '1px solid var(--border-color)',
          background: 'var(--bg-primary)', color: 'var(--text-primary)', outline: 'none',
          fontFamily: mono ? 'var(--font-mono)' : undefined,
        }} />
    </div>
  );
}

export function StatCard({ label, value, unit }: { label: string; value: string | number; unit?: string }) {
  return (
    <div style={{ padding: '10px 14px', background: 'var(--bg-primary)', borderRadius: 8, border: '1px solid var(--border-color)' }}>
      <div style={{ fontSize: 10, color: 'var(--text-muted)' }}>{label}</div>
      <div style={{ fontSize: 15, fontWeight: 600, color: 'var(--text-primary)', marginTop: 2 }}>
        {typeof value === 'number' ? value.toLocaleString() : value}
        {unit !== '' && <span style={{ fontSize: 11, fontWeight: 400, color: 'var(--text-muted)', marginLeft: 3 }}>{unit || ' tok'}</span>}
      </div>
    </div>
  );
}

// Small iOS-style switch used by PageDesktop.
export function Toggle({ on, onChange }: { on: boolean; onChange: (v: boolean) => void }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      onClick={() => onChange(!on)}
      style={{
        width: 38, height: 22, borderRadius: 11, border: 'none', cursor: 'pointer',
        background: on ? 'var(--accent)' : 'var(--border-color)', position: 'relative',
        transition: 'background 0.15s', padding: 0,
      }}
    >
      <span style={{
        position: 'absolute', top: 2, left: on ? 18 : 2, width: 18, height: 18,
        borderRadius: '50%', background: '#fff', transition: 'left 0.15s',
        boxShadow: '0 1px 2px rgba(0,0,0,0.3)',
      }} />
    </button>
  );
}
