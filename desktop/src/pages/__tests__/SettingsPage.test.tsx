// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, cleanup } from '@testing-library/react';
import SettingsPage from '../SettingsPage';
import { useAppStore } from '../../stores/appStore';

// Stub i18next entirely so the store's i18n bootstrap (i18n/index.ts) does not
// initialize a real instance inside jsdom.
vi.mock('i18next', () => ({
  default: {
    use: () => ({ init: () => {} }),
    t: (key: string) => key,
  },
}));
vi.mock('react-i18next', () => ({
  // `i18n` is part of the real hook's return value and some pages read
  // i18n.language directly; omitting it crashes those pages on render.
  useTranslation: () => ({ t: (key: string) => key, i18n: { language: 'zh-CN' } }),
  initReactI18next: { type: '3rdParty', init: () => {} },
}));

// jsdom does not implement matchMedia; SettingsPage needs it for the "auto"
// theme branch.
beforeEach(() => {
  window.matchMedia = window.matchMedia || (() => ({
    matches: false,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
  })) as unknown as typeof window.matchMedia;
  useAppStore.setState({ models: [], customModels: [] });
});

function clickTheme(label: string) {
  fireEvent.click(screen.getByText(label));
}

describe('SettingsPage theme switching', () => {
  beforeEach(() => cleanup());

  it('renders nothing when closed', () => {
    const { container } = render(<SettingsPage visible={false} onClose={() => {}} />);
    expect(container.firstChild).toBeNull();
  });

  it('does not touch the theme on open (App owns the initial data-theme)', () => {
    render(<SettingsPage visible onClose={() => {}} />);
    expect(document.documentElement.getAttribute('data-theme')).toBeNull();
    expect(localStorage.getItem('icode.theme')).toBeNull();
  });

  it('switches to light theme and persists it', () => {
    render(<SettingsPage visible onClose={() => {}} />);
    clickTheme('settings.light');
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    expect(localStorage.getItem('icode.theme')).toBe('light');
  });

  it('switches back to dark theme', () => {
    render(<SettingsPage visible onClose={() => {}} />);
    clickTheme('settings.light');
    clickTheme('settings.dark');
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
    expect(localStorage.getItem('icode.theme')).toBe('dark');
  });

  it('auto theme resolves via prefers-color-scheme', () => {
    window.matchMedia = (() => ({ matches: true })) as unknown as typeof window.matchMedia;
    render(<SettingsPage visible onClose={() => {}} />);
    clickTheme('settings.auto');
    expect(document.documentElement.getAttribute('data-theme')).toBe('light');
    expect(localStorage.getItem('icode.theme')).toBe('auto');
  });
});

// Every page used to live in one 1,800-line file; they now sit in
// components/settings/. These two tests are what keeps that split honest — a
// page whose props or store assumptions drifted fails here, not in a bug report.
describe('SettingsPage navigation', () => {
  beforeEach(() => cleanup());

  it('renders every page without crashing', () => {
    render(<SettingsPage visible onClose={() => {}} />);
    const pages = [
      'pageModels', 'pageMCP', 'pageTools', 'pageSkills', 'pageBilling',
      'pageUpdates', 'pageNetwork', 'pageShortcuts', 'pageDesktop',
      'pageAutomations', 'pageAbout', 'pageGeneral',
    ];
    for (const id of pages) {
      const nav = screen.getByText(`settings.${id}`);
      fireEvent.click(nav);
      // The nav label and the header title both render the same key once the
      // page is selected; a single match would mean the switch did not happen.
      expect(screen.getAllByText(`settings.${id}`).length).toBeGreaterThan(1);
    }
  });

  it('closes from the header button', () => {
    const onClose = vi.fn();
    render(<SettingsPage visible onClose={onClose} />);
    fireEvent.click(screen.getByLabelText('settings.close'));
    expect(onClose).toHaveBeenCalled();
  });
});
