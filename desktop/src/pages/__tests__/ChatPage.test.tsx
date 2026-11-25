// @vitest-environment jsdom
import React from 'react';
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, cleanup, waitFor } from '@testing-library/react';
import ChatPage from '../ChatPage';
import { useAppStore, type Session } from '../../stores/appStore';
import { streamChat } from '../../lib/chatStream';
import { apiForkSession } from '../../lib/sessionMessages';
import { apiRespondPermission } from '../../lib/permissionApi';
import i18n from '../../i18n';

vi.mock('i18next', () => ({
  default: {
    use: () => ({ init: () => {} }),
    t: (key: string) => key,
  },
}));
vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string) => key }),
  initReactI18next: { type: '3rdParty', init: () => {} },
}));
vi.mock('../../components/Composer', () => ({
  default: ({ onSubmit }: { onSubmit: (text: string) => void }) => (
    <button onClick={() => onSubmit('hello')}>send-test</button>
  ),
}));
vi.mock('../../components/FilePicker', () => ({ default: () => null }));
vi.mock('../../components/ModelPicker', () => ({ default: () => null }));
vi.mock('../../components/CommandPalette', () => ({
  default: () => null,
  useCommandPalette: () => ({ open: false, setOpen: vi.fn() }),
}));
vi.mock('../../components/Markdown', () => ({ default: ({ text }: { text: string }) => <div>{text}</div> }));
vi.mock('../../lib/messageWindow', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../lib/messageWindow')>()),
  // jsdom has no layout; render every row so the fork action is testable.
  computeWindow: (_heights: unknown, opts: { count: number }) => ({
    first: 0, last: opts.count - 1, padTop: 0, padBottom: 0, totalHeight: 0,
  }),
}));
vi.mock('../../lib/chatStream', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../lib/chatStream')>()),
  streamChat: vi.fn(),
}));
vi.mock('../../lib/sessionMessages', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../lib/sessionMessages')>()),
  apiForkSession: vi.fn(),
}));
vi.mock('../../lib/permissionApi', () => ({ apiRespondPermission: vi.fn() }));

const streamMock = vi.mocked(streamChat);
const forkMock = vi.mocked(apiForkSession);
const respondMock = vi.mocked(apiRespondPermission);

function session(messages: Session['messages'] = []): Session {
  return {
    id: 's1', title: 'test', modelId: 'm', provider: 'p',
    createdAt: Date.now(), messages,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  HTMLElement.prototype.scrollIntoView = vi.fn();
  useAppStore.setState({
    sessions: [session()],
    activeSessionId: 's1',
    openTabIds: ['s1'],
    backendUrl: 'http://backend',
    selectedModel: 'm',
    models: [{ id: 'm', name: 'model', provider: 'p', plan: 'test' }],
    streamingSessions: {},
    tokenUsage: { input: 0, output: 0, cacheHit: 0, cost: '', saved: 0 },
  });
  (window as unknown as { icode?: unknown }).icode = undefined;
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('ChatPage control-plane integration', () => {
  it('keeps a permission request retryable after a failed response', async () => {
    streamMock.mockImplementation(async (_url, _payload, onEvent) => {
      onEvent({
        type: 'permission',
        permission: { request_id: 'r1', tool: 'bash', prompt: 'run command?', severity: 'high' },
      });
    });
    respondMock.mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce(undefined);

    render(<ChatPage sessionId="s1" />);
    fireEvent.click(screen.getByText('send-test'));

    const dialog = await screen.findByRole('dialog');
    fireEvent.click(screen.getByText(i18n.t('permission.allow')));

    expect((await screen.findByRole('alert')).textContent).toContain(i18n.t('permission.respondFailed'));
    expect(screen.getByRole('dialog')).toBe(dialog);
    expect(respondMock).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByText(i18n.t('permission.allow')));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(respondMock).toHaveBeenCalledTimes(2);
  });

  it('does not create a local fork branch when the atomic fork request fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {});
    const alertMock = vi.spyOn(window, 'alert').mockImplementation(() => {});
    forkMock.mockRejectedValueOnce(new Error('fork failed'));
    useAppStore.setState({
      sessions: [session([{ id: 'u1', role: 'user', content: 'hello', timestamp: Date.now() }])],
    });

    render(<ChatPage sessionId="s1" />);
    fireEvent.click(screen.getByTitle(i18n.t('chat.forkFromTitle')));

    await waitFor(() => expect(alertMock).toHaveBeenCalledWith(i18n.t('chat.forkFailed')));
    expect(forkMock).toHaveBeenCalledWith('http://backend', 's1', 'u1');
    expect(useAppStore.getState().sessions).toHaveLength(1);
    expect(useAppStore.getState().activeSessionId).toBe('s1');
  });
});
