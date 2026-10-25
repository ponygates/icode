import React from 'react';
import { useTranslation } from 'react-i18next';
import { useAppStore } from '../../stores/appStore';
import { Section, StatCard } from './primitives';

// ═══════════════════════════════════════════════════════════════
// Page: Billing
// ═══════════════════════════════════════════════════════════════

export function PageBilling({ store }: { store: ReturnType<typeof useAppStore.getState> }) {
  const { t } = useTranslation();
  return (
    <div style={{display:'flex',flexDirection:'column',gap:16}}>
      <Section title={t('settings.billingTitle')}>
        <div style={{display:'grid', gridTemplateColumns:'1fr 1fr', gap:10}}>
          <StatCard label={t('settings.inputTokens')} value={store.tokenUsage.input} />
          <StatCard label={t('settings.outputTokens')} value={store.tokenUsage.output} />
          <StatCard label={t('settings.cacheHitLabel')} value={store.tokenUsage.cacheHit} />
          <StatCard label={t('settings.estCost')} value={store.tokenUsage.cost} unit="" />
        </div>
      </Section>
    </div>
  );
}

