import React, { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../stores/appStore';
import { PageTools, PageUpdates, PageAbout, PageNetwork, PageAutomations } from './SettingsPagesExtra';
import {
  Settings, X, Globe, Shield, Cpu, Laptop,
  Zap, Wrench, Boxes, DollarSign, RefreshCw, Info, Timer,
} from 'lucide-react';
import { PageGeneral } from '../components/settings/PageGeneral';
import { PageModels } from '../components/settings/PageModels';
import { PageMCP } from '../components/settings/PageMCP';
import { PageSkills } from '../components/settings/PageSkills';
import { PageBilling } from '../components/settings/PageBilling';
import { PageShortcuts } from '../components/settings/PageShortcuts';
import { PageDesktop } from '../components/settings/PageDesktop';
import { maskStyle, modalStyle, sideStyle, mainStyle, headStyle, bodyStyle, closeBtn } from '../components/settings/settingsStyles';

// ═══════════════════════════════════════════════════════════════
// Reasonix-style Settings Modal
// ═══════════════════════════════════════════════════════════════
//
// This file is the shell only: the left nav, the header and the page switch.
// Every page lives in ../components/settings/ so a change to the MCP form no
// longer means scrolling past the model picker. Shared layout and control
// styles moved to settingsStyles.ts, the small building blocks (Section,
// Field, StatCard, Toggle) to primitives.tsx.

type PageId = 'general' | 'models' | 'mcp' | 'skills' | 'billing' | 'shortcuts' | 'tools' | 'updates' | 'about' | 'desktop' | 'network' | 'automations';

interface PageMeta { id: PageId; icon: React.ElementType; labelKey: string; }

const PAGES: PageMeta[] = [
  { id: 'general',  icon: Settings,    labelKey: 'pageGeneral' },
  { id: 'models',   icon: Cpu,         labelKey: 'pageModels' },
  { id: 'mcp',      icon: Wrench,      labelKey: 'pageMCP' },
  { id: 'tools',    icon: Shield,      labelKey: 'pageTools' },
  { id: 'skills',   icon: Zap,         labelKey: 'pageSkills' },
  { id: 'billing',  icon: DollarSign,  labelKey: 'pageBilling' },
  { id: 'updates',  icon: RefreshCw,   labelKey: 'pageUpdates' },
  { id: 'network',  icon: Globe,        labelKey: 'pageNetwork' },
  { id: 'shortcuts',icon: Boxes,       labelKey: 'pageShortcuts' },
  { id: 'desktop',  icon: Laptop,      labelKey: 'pageDesktop' },
  { id: 'automations', icon: Timer,    labelKey: 'pageAutomations' },
  { id: 'about',    icon: Info,        labelKey: 'pageAbout' },
];

// ═══════════════════════════════════════════════════════════════
// Main Settings Component
// ═══════════════════════════════════════════════════════════════

const SettingsPage: React.FC<{ visible: boolean; onClose: () => void }> = ({ visible, onClose }) => {
  const [page, setPage] = useState<PageId>('general');
  const store = useAppStore();
  const { t } = useTranslation();

  if (!visible) return null;

  return (
    <div style={maskStyle} onClick={onClose}>
      <div style={modalStyle} onClick={(e) => e.stopPropagation()}>
        {/* Left nav — Reasonix settings-side pattern */}
        <nav style={sideStyle}>
          <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', padding: '16px 20px 12px' }}>
            {t('settings.title')}
          </div>
          {PAGES.map((p) => {
            const Icon = p.icon;
            const active = page === p.id;
            return (
              <div key={p.id}
                onClick={() => setPage(p.id)}
                style={{
                  display: 'flex', alignItems: 'center', gap: 10,
                  padding: '8px 20px', cursor: 'pointer', fontSize: 13,
                  color: active ? 'var(--text-primary)' : 'var(--text-secondary)',
                  background: active ? 'var(--accent-soft)' : 'transparent',
                  borderRight: active ? `2px solid var(--accent)` : '2px solid transparent',
                  fontWeight: active ? 500 : 400,
                  transition: 'all 0.12s',
                }}
              >
                <Icon size={14} />
                {t(`settings.${p.labelKey}`)}
              </div>
            );
          })}
        </nav>

        {/* Right content — Reasonix settings-main pattern */}
        <div style={mainStyle}>
          <div style={headStyle}>
            <div>
              <div style={{ fontSize: 15, fontWeight: 600, color: 'var(--text-primary)' }}>
                {t(`settings.${PAGES.find(p => p.id === page)?.labelKey || 'pageGeneral'}`)}
              </div>
              <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 2 }}>
                {t(page === 'models' ? 'settings.subtitleModels' : 'settings.subtitleGeneral')}
              </div>
            </div>
            <button onClick={onClose} style={closeBtn} aria-label={t('settings.close')}><X size={17} /></button>
          </div>

          <div style={bodyStyle}>
            {page === 'general' && <PageGeneral store={store} />}
            {page === 'models' && <PageModels store={store} />}
            {page === 'mcp' && <PageMCP store={store} />}
            {page === 'tools' && <PageTools store={store} />}
            {page === 'skills' && <PageSkills />}
            {page === 'billing' && <PageBilling store={store} />}
            {page === 'updates' && <PageUpdates store={store} />}
            {page === 'network' && <PageNetwork store={store} />}
            {page === 'shortcuts' && <PageShortcuts />}
            {page === 'desktop' && <PageDesktop store={store} />}
            {page === 'automations' && <PageAutomations store={store} />}
            {page === 'about' && <PageAbout store={store} />}
          </div>
        </div>
      </div>
    </div>
  );
};

export default React.memo(SettingsPage);
