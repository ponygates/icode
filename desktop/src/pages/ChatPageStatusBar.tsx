import React from 'react';
import { useTranslation } from 'react-i18next';
import { Cpu, Shield, GitBranch } from 'lucide-react';
import WorkspaceSwitcher from '../components/WorkspaceSwitcher';
import type { Model } from '../stores/appStore';
import { Pill } from './ChatPage.shared';

interface ChatPageStatusBarProps {
  currentModel?: Model;
  selectedModel: string;
  mode: string;
  tokenUsage: { input: number; output: number; cacheHit: number; cost: string; saved: number };
  gitBranch: string;
  branchCopied: boolean;
  onOpenSettings: () => void;
  onSetBranchCopied: (copied: boolean) => void;
}

export default function ChatPageStatusBar(props: ChatPageStatusBarProps) {
  const { t } = useTranslation();
  const { onOpenSettings, onSetBranchCopied } = props;
  return (
  <>
    {/* Status bar — full metrics like Reasonix */}
    <div style={{
      display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap',
      padding: '5px 16px', fontSize: 11, color: 'var(--text-muted)',
      background: 'var(--bg-primary)', borderTop: '0.5px solid var(--border-color)',
    }}>
      <Pill icon={<Cpu size={12} />} label={props.currentModel?.name || props.selectedModel} onClick={onOpenSettings} />
      <Pill icon={<span>◈</span>} label={props.currentModel?.provider || 'openrouter'} onClick={onOpenSettings} />
      <Pill icon={<Shield size={12} />} label={props.mode} onClick={onOpenSettings} />
      {/* CWD — click opens the workspace switcher (choose / re-bind a
          folder). The old window.icode.openFolder only exists on the
          Electron build, so it never worked on the WebView2 desktop. */}
      <WorkspaceSwitcher compact />
      {/* Git branch — click copies the branch name (with feedback) */}
      <Pill
        icon={<GitBranch size={12} />}
        label={props.gitBranch ? (props.branchCopied ? t('chat.copied') : props.gitBranch) : '—'}
        title={props.gitBranch ? t('chat.copyBranch') : t('chat.noBranch')}
        onClick={() => {
          if (props.gitBranch && navigator.clipboard) {
            navigator.clipboard.writeText(props.gitBranch).catch(() => {});
            onSetBranchCopied(true);
            setTimeout(() => onSetBranchCopied(false), 2000);
          }
        }}
      />
      <span style={{ marginLeft: 'auto', display: 'flex', gap: 14 }}>
        <span>↑{props.tokenUsage.input.toLocaleString()}</span>
        <span>↓{props.tokenUsage.output.toLocaleString()}</span>
        <span style={{ color: 'var(--success)' }}>
          {t('token.cacheHit')}: {props.tokenUsage.cacheHit > 0
            ? ((props.tokenUsage.cacheHit / (props.tokenUsage.input + props.tokenUsage.output + 1)) * 100).toFixed(1) + '%'
            : '0%'}
        </span>
        <span style={{ fontWeight: 500 }}>{t('token.cost')}: {props.tokenUsage.cost}</span>
      </span>
    </div>
  </>
  );
}
