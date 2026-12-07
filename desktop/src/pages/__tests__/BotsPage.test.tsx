// @vitest-environment jsdom
import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { render, screen, fireEvent, cleanup, waitFor } from '@testing-library/react';
import BotsPage, { fmtTokens } from '../BotsPage';
import { useAppStore } from '../../stores/appStore';

vi.mock('i18next', () => ({
  default: { use: () => ({ init: () => {} }), t: (key: string) => key },
}));
vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, opts?: Record<string, unknown>) =>
      opts ? `${key}(${JSON.stringify(opts)})` : key,
  }),
  initReactI18next: { type: '3rdParty', init: () => {} },
}));
// BotsPage only uses the router for the back button.
vi.mock('react-router-dom', () => ({ useNavigate: () => vi.fn() }));

type Call = { url: string; method: string; body?: unknown };

/** Returns a fetch stub that serves GET /api/bots from `snapshot` and records POSTs. */
function stubApi(snapshot: unknown): { calls: Call[]; setSnapshot: (s: unknown) => void } {
  const calls: Call[] = [];
  let current = snapshot;
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method || 'GET';
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      calls.push({ url, method, body });
      const data = method === 'GET' ? current : { ok: true };
      return { ok: true, json: async () => data } as Response;
    }),
  );
  return { calls, setSnapshot: (s) => { current = s; } };
}

const past = '2001-01-01T00:00:00Z';
const future = '2999-01-01T09:00:00Z';

const snapshot = (over: Record<string, unknown> = {}) => ({
  bots: [
    {
      name: 'coder', identity: 'writes code', status: 'working', last_output: 'ok', last_wake: past,
      tokens_total: 1234, rounds: 3, schedule: 'daily:09:00', next_wake: future,
      session: 'ibot:coder', work_dir: 'E:/repo/.icode/worktrees/x', branch: 'icode/ibot-coder-1',
      pending: 1, tokens_today: 23456, daily_budget: 600000,
    },
    { name: 'lead', identity: 'plans', status: 'stopped', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 },
  ],
  history: [],
  dropped: 0,
  pending: [
    { id: 'p1', bot: 'coder', tool: 'bash', command: 'go test ./...', prompt: 'go test ./...', created_at: past },
    { id: 'p2', bot: 'coder', tool: 'write_file', prompt: 'patch main.go', created_at: past },
  ],
  ...over,
});

beforeEach(() => useAppStore.setState({ backendUrl: 'http://api' }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.restoreAllMocks(); });

const posts = (c: Call[], path: string) => c.filter((x) => x.method === 'POST' && x.url === `http://api${path}`);

describe('BotsPage approval queue', () => {
  it('lists every pending call with its bot, tool and action', async () => {
    stubApi(snapshot());
    render(<BotsPage />);
    expect(await screen.findByText('bots.pendingBadge({"count":2})')).toBeTruthy();
    expect(screen.getByText('go test ./...')).toBeTruthy();
    expect(screen.getByText('patch main.go')).toBeTruthy();
    expect(screen.getAllByText('@coder').length).toBeGreaterThanOrEqual(2);
  });

  it('posts the decision for the right pending id', async () => {
    const { calls } = stubApi(snapshot());
    render(<BotsPage />);
    await screen.findByText('go test ./...');

    // 按钮 busy 期间禁用，所以逐个点、逐个等。
    fireEvent.click(screen.getAllByText('bots.deny')[0]);
    await waitFor(() => expect(posts(calls, '/api/bots/approve').length).toBe(1));

    fireEvent.click(screen.getAllByText('bots.always')[1]);
    await waitFor(() => expect(posts(calls, '/api/bots/approve').length).toBe(2));
    expect(posts(calls, '/api/bots/approve').map((c) => c.body)).toEqual([
      { id: 'p1', decision: 'deny' },
      { id: 'p2', decision: 'allow_all' },
    ]);
  });

  it('renders nothing in the queue when no approval is waiting', async () => {
    stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    await screen.findByText('@coder');
    expect(screen.queryByText('bots.pendingTitle')).toBeNull();
  });
});

describe('BotsPage resident status', () => {
  it('shows schedule, budget and branch on the card', async () => {
    stubApi(snapshot());
    render(<BotsPage />);
    // 待审批卡片里也有 @coder，所以用 findAll。
    await screen.findAllByText('@coder');
    expect(screen.getByText(/bots\.schedule\(/)).toBeTruthy();
    expect(screen.getByText('bots.waitingApproval · 1')).toBeTruthy();
    expect(
      screen.getByText('bots.budget({"used":"23.5k","limit":"600.0k"})'),
    ).toBeTruthy();
    expect(
      screen.getByText('bots.branch({"branch":"icode/ibot-coder-1"})'),
    ).toBeTruthy();
  });

  it('marks the next wake as due once it has passed', async () => {
    stubApi(snapshot({
      bots: [{ name: 'watch', identity: '', status: 'idle', last_output: '', last_wake: past, tokens_total: 0, rounds: 0, schedule: 'every:30m', next_wake: past }],
    }));
    render(<BotsPage />);
    expect((await screen.findByText(/bots\.schedule\(/)).textContent).toContain('bots.due');
  });

  it('offers restart only while a bot is stopped and posts to /start', async () => {
    const { calls } = stubApi(snapshot());
    render(<BotsPage />);
    const start = await screen.findByTitle('bots.startAll');
    fireEvent.click(start);
    await waitFor(() => expect(posts(calls, '/api/bots/start').length).toBe(1));
    expect(posts(calls, '/api/bots/start')[0].body).toEqual({});
  });

  it('hides restart when every bot is running', async () => {
    stubApi(snapshot({
      pending: [],
      bots: [{ name: 'lead', identity: '', status: 'idle', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 }],
    }));
    render(<BotsPage />);
    await screen.findByText('@lead');
    expect(screen.queryByTitle('bots.startAll')).toBeNull();
  });

  it('tolerates an old backend that omits the resident fields', async () => {
    stubApi(snapshot({
      pending: [],
      bots: [{ name: 'old', identity: '', status: 'idle', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 }],
    }));
    render(<BotsPage />);
    expect(await screen.findByText('@old')).toBeTruthy();
    expect(screen.queryByText(/bots\.schedule\(/)).toBeNull();
    expect(screen.queryByText(/bots\.budget\(/)).toBeNull();
  });
});

describe('fmtTokens', () => {
  it('compacts large counts and leaves small ones alone', () => {
    expect(fmtTokens(0)).toBe('0');
    expect(fmtTokens(999)).toBe('999');
    expect(fmtTokens(23_456)).toBe('23.5k');
    expect(fmtTokens(1_234_567)).toBe('1.2M');
  });
});
