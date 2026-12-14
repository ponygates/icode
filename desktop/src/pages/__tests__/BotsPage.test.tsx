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
function stubApi(
  snapshot: unknown,
  turns: Record<string, unknown[]> = {},
  postResponses: Record<string, unknown> = {},
): { calls: Call[]; setSnapshot: (s: unknown) => void } {
  const calls: Call[] = [];
  let current = snapshot;
  let currentTurns = turns;
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      const method = init?.method || 'GET';
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      calls.push({ url, method, body });
      let data: unknown = method === 'GET' ? current : { ok: true };
      // 个别 POST 需要特定响应体（如 /create 要回 bot 名）：按路径覆写。
      const scripted = Object.entries(postResponses).find(([p]) => url === `http://api${p}`);
      if (method === 'POST' && scripted) {
        data = scripted[1];
      }
      const match = /\/api\/bots\/([^/]+)\/transcript$/.exec(url);
      if (method === 'GET' && match) {
        data = { ok: true, turns: currentTurns[decodeURIComponent(match[1])] || [] };
      }
      // A reset really does clear the server-side transcript. Mirror that, so
      // the 1.5s chat poll cannot resurrect stale turns in the middle of an
      // assertion.
      const reset = /\/api\/bots\/([^/]+)\/reset$/.exec(url);
      if (method === 'POST' && reset) {
        currentTurns = { ...currentTurns, [decodeURIComponent(reset[1])]: [] };
      }
      return { ok: true, json: async () => data } as Response;
    }),
  );
  return { calls, setSnapshot: (s) => { current = s; } };
}

const snapshotGets = (c: Call[]) =>
  c.filter((x) => x.method === 'GET' && x.url === 'http://api/api/bots').length;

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
  leader: 'lead',
  pending: [
    { id: 'p1', bot: 'coder', tool: 'bash', command: 'go test ./...', prompt: 'go test ./...', created_at: past },
    { id: 'p2', bot: 'coder', tool: 'write_file', prompt: 'patch main.go', created_at: past },
  ],
  ...over,
});

beforeEach(() => useAppStore.setState({ backendUrl: 'http://api' }));
afterEach(() => {
  cleanup();
  // Any test that shadows document.hidden must not leak it into the next one.
  delete (document as unknown as Record<string, unknown>).hidden;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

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

describe('BotsPage QBot-style turn transcript', () => {
  const turn = (over: Record<string, unknown> = {}) => ({
    id: 't1', from: 'user', type: 'chat', input: 'fix the bug', output: 'patched main.go',
    activity: ['调用模型 claude', 'bash: go test ./...'], status: 'done', tokens: 321, started: past, ...over,
  });

  it('shows live current step, queued count and model', async () => {
    stubApi(snapshot({
      pending: [],
      bots: [{
        name: 'coder', identity: 'writes code', status: 'working', last_output: '', last_wake: past,
        tokens_total: 0, rounds: 1, current: '调用模型 claude-sonnet', queued: 2, model: 'claude-sonnet',
      }],
    }));
    render(<BotsPage />);
    expect(await screen.findByText('调用模型 claude-sonnet')).toBeTruthy();
    expect(screen.getByText('bots.queued({"count":2})')).toBeTruthy();
  });

  it('loads and renders a replayable turn with activity, output and status', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }), { coder: [turn()] });
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    fireEvent.click(screen.getAllByTitle('bots.chat')[0]);

    expect(await screen.findByText('fix the bug')).toBeTruthy();
    expect(screen.getByText('patched main.go')).toBeTruthy();
    expect(screen.getByText('bots.activity({"count":2})')).toBeTruthy();
    expect(screen.getByText('bots.turnStatus.done')).toBeTruthy();
    expect(calls.some((c) => c.method === 'GET' && c.url === 'http://api/api/bots/coder/transcript')).toBe(true);
  });

  it('posts interrupt for the working bot', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    const btn = await screen.findByTitle('bots.interrupt');
    fireEvent.click(btn);
    await waitFor(() => expect(posts(calls, '/api/bots/coder/interrupt').length).toBe(1));
  });

  it('confirms, posts reset and clears the visible transcript', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true);
    const { calls } = stubApi(snapshot({
      pending: [],
      bots: [{ name: 'coder', identity: '', status: 'idle', last_output: '', last_wake: past, tokens_total: 0, rounds: 1 }],
    }), { coder: [turn()] });
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    fireEvent.click(screen.getAllByTitle('bots.chat')[0]);
    await screen.findByText('fix the bug');

    fireEvent.click(screen.getByTitle('bots.reset'));
    await waitFor(() => expect(posts(calls, '/api/bots/coder/reset').length).toBe(1));
    expect(confirm).toHaveBeenCalled();
    expect(await screen.findByText('bots.chatEmpty')).toBeTruthy();
  });

  it('offers reset for a stopped bot too, not just an idle one', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true);
    const { calls } = stubApi(snapshot({
      pending: [],
      bots: [{ name: 'lead', identity: '', status: 'stopped', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 }],
    }));
    render(<BotsPage />);
    fireEvent.click(await screen.findByTitle('bots.reset'));
    await waitFor(() => expect(posts(calls, '/api/bots/lead/reset').length).toBe(1));
    expect(confirm).toHaveBeenCalled();
  });

  it('issues exactly one transcript request when a chat is opened', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }), { coder: [turn()] });
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    fireEvent.click(screen.getAllByTitle('bots.chat')[0]);
    await screen.findByText('fix the bug');

    // Opening a chat used to fire one fetch from the state updater and another
    // from the poll effect; the guard + effect-only load keeps it at one.
    const gets = calls.filter((c) => c.method === 'GET' && c.url.endsWith('/transcript'));
    expect(gets.length).toBe(1);
  });
});

describe('BotsPage resilience', () => {
  it('shows a loading placeholder until the first snapshot arrives', async () => {
    let release: (v: unknown) => void = () => {};
    vi.stubGlobal('fetch', vi.fn(() => new Promise((res) => { release = res; })));
    render(<BotsPage />);
    expect(screen.getByText('bots.loading')).toBeTruthy();

    release({ ok: true, json: async () => snapshot({ pending: [] }) });
    expect(await screen.findAllByText('@coder')).toBeTruthy();
    expect(screen.queryByText('bots.loading')).toBeNull();
  });

  it('surfaces a backend failure instead of an empty squad, and retries on demand', async () => {
    let fail = true;
    const calls: Call[] = [];
    vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, method: init?.method || 'GET' });
      if (fail) throw new TypeError('Failed to fetch');
      return { ok: true, json: async () => snapshot({ pending: [] }) } as Response;
    }));

    render(<BotsPage />);
    expect(await screen.findByText('bots.loadFailed')).toBeTruthy();
    expect(screen.getByText('Failed to fetch')).toBeTruthy();
    // A dead backend must never read as "the squad is empty".
    expect(screen.queryByText('bots.empty')).toBeNull();

    fail = false;
    fireEvent.click(screen.getByText('bots.retry'));
    expect(await screen.findAllByText('@coder')).toBeTruthy();
    expect(screen.queryByText('bots.loadFailed')).toBeNull();
  });

  it('reports a non-OK response as a failure too', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => ({ ok: false, status: 503, json: async () => ({}) }) as Response));
    render(<BotsPage />);
    expect(await screen.findByText('bots.loadFailed')).toBeTruthy();
    expect(screen.getByText('HTTP 503')).toBeTruthy();
  });

  it('skips polls while the tab is hidden and refreshes on return', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    const before = snapshotGets(calls);

    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
    document.dispatchEvent(new Event('visibilitychange'));
    expect(snapshotGets(calls)).toBe(before);

    Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() => expect(snapshotGets(calls)).toBeGreaterThan(before));
  });
});

describe('BotsPage question cards', () => {
  const question = {
    id: 'botq-1', bot: 'coder', question: '用哪个目录？', options: ['src', 'test'], created_at: past,
  };
  const asking = () => snapshot({
    pending: [],
    questions: [question],
    bots: [{
      name: 'coder', identity: 'writes code', status: 'working', last_output: '', last_wake: past,
      tokens_total: 0, rounds: 1, questions: 1,
    }],
  });

  it('lists every waiting question with its numbered options', async () => {
    stubApi(asking());
    render(<BotsPage />);
    expect(await screen.findByText('用哪个目录？')).toBeTruthy();
    expect(screen.getByText('1. src')).toBeTruthy();
    expect(screen.getByText('2. test')).toBeTruthy();
    expect(screen.getByText('bots.questionBadge({"count":1})')).toBeTruthy();
    // The bot card says which bot is parked, not just "something is waiting".
    expect(screen.getByText('bots.waitingQuestion · 1')).toBeTruthy();
  });

  it('posts the clicked option index for the right question id', async () => {
    const { calls } = stubApi(asking());
    render(<BotsPage />);
    await screen.findByText('用哪个目录？');

    fireEvent.click(screen.getByText('2. test'));
    await waitFor(() => expect(posts(calls, '/api/bots/answer').length).toBe(1));
    expect(posts(calls, '/api/bots/answer')[0].body).toEqual({ id: 'botq-1', index: 1 });
  });

  it('renders no question block when nothing is waiting', async () => {
    stubApi(snapshot({ pending: [], questions: [] }));
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    expect(screen.queryByText('bots.questionTitle')).toBeNull();
  });

  it('tolerates an old backend that omits questions entirely', async () => {
    stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    expect(screen.queryByText('bots.questionTitle')).toBeNull();
  });
});

describe('BotsPage group leader', () => {
  it('marks the leader card with a star and the tell bar names it', async () => {
    stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    expect(await screen.findByTitle('bots.leader')).toBeTruthy();
    expect(screen.getByPlaceholderText('bots.tellPlaceholder({"name":"lead"})')).toBeTruthy();
    // 主 bot 卡不出现"设为主 bot/移出群"，非主卡出现。
    expect((await screen.findAllByTitle('bots.makeLeader')).length).toBe(1);
    expect(screen.getAllByTitle('bots.remove').length).toBe(1);
  });

  it('posts the tell draft to the leader endpoint', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    const input = await screen.findByPlaceholderText('bots.tellPlaceholder({"name":"lead"})');
    fireEvent.change(input, { target: { value: 'ship v0.5.2' } });
    fireEvent.click(screen.getByText('bots.tell'));
    await waitFor(() => expect(posts(calls, '/api/bots/tell').length).toBe(1));
    expect(posts(calls, '/api/bots/tell')[0].body).toEqual({ message: 'ship v0.5.2' });
  });

  it('offers make-leader on non-leader cards and posts the switch', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    fireEvent.click(await screen.findByTitle('bots.makeLeader'));
    await waitFor(() => expect(posts(calls, '/api/bots/leader').length).toBe(1));
    expect(posts(calls, '/api/bots/leader')[0].body).toEqual({ name: 'coder' });
  });

  it('confirms and posts remove for a non-leader member', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true);
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    fireEvent.click(await screen.findByTitle('bots.remove'));
    await waitFor(() => expect(posts(calls, '/api/bots/coder/remove').length).toBe(1));
    expect(confirm).toHaveBeenCalled();
  });

  it('keeps a cancelled remove from hitting the endpoint', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    fireEvent.click(await screen.findByTitle('bots.remove'));
    expect(confirm).toHaveBeenCalled();
    expect(posts(calls, '/api/bots/coder/remove').length).toBe(0);
  });

  it('posts add with the given source', async () => {
    const { calls } = stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    const input = await screen.findByPlaceholderText('bots.addPlaceholder');
    fireEvent.change(input, { target: { value: 'reviewer' } });
    fireEvent.click(screen.getByText('bots.add'));
    await waitFor(() => expect(posts(calls, '/api/bots/add').length).toBe(1));
    expect(posts(calls, '/api/bots/add')[0].body).toEqual({ source: 'reviewer' });
  });

  it('tolerates an old backend without the leader field', async () => {
    stubApi(snapshot({ pending: [], leader: undefined }));
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    expect(screen.queryByTitle('bots.leader')).toBeNull();
    expect(screen.getByPlaceholderText('bots.tellNoLeader')).toBeTruthy();
    // 没有主 bot 时派活按钮保持禁用，不能把任务发进虚空。
    expect((screen.getByText('bots.tell').closest('button') as HTMLButtonElement).disabled).toBe(true);
  });
});

describe('BotsPage leader report', () => {
  it('renders the latest leader report card with bot name and text', async () => {
    stubApi(snapshot({
      pending: [],
      report: { id: 'turn-7', bot: 'lead', text: '任务完成：重构了 utils 并通过测试。', time: past },
    }));
    render(<BotsPage />);
    expect(await screen.findByText('bots.reportTitle({"name":"lead"})')).toBeTruthy();
    expect(screen.getByText(/重构了 utils 并通过测试/)).toBeTruthy();
  });

  it('renders no report card when the backend has none yet', async () => {
    stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    await screen.findAllByText('@coder');
    expect(screen.queryByText(/bots\.reportTitle/)).toBeNull();
  });
});

describe('BotsPage round-finished toast', () => {
  // The 2s squad poll is real here: flip the snapshot and wait for the next
  // tick to assert the working→idle transition toast.
  it('toasts when a bot transitions working→idle between polls', async () => {
    const api = stubApi(snapshot());
    render(<BotsPage />);
    await screen.findAllByText('@coder'); // first poll registered coder as working
    api.setSnapshot(snapshot({
      bots: [
        {
          name: 'coder', identity: 'writes code', status: 'idle', last_output: 'ok', last_wake: past,
          tokens_total: 1234, rounds: 3, schedule: 'daily:09:00', next_wake: future,
          session: 'ibot:coder', work_dir: 'E:/repo/.icode/worktrees/x', branch: 'icode/ibot-coder-1',
          pending: 1, tokens_today: 23456, daily_budget: 600000,
        },
        { name: 'lead', identity: 'plans', status: 'stopped', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 },
      ],
    }));
    expect(await screen.findByRole('status', {}, { timeout: 5000 })).toBeTruthy();
    expect(screen.getByText('bots.doneToast({"names":"@coder"})')).toBeTruthy();
  }, 10000);

  it('does not toast for bots that were never seen working', async () => {
    stubApi(snapshot({
      bots: [
        {
          name: 'coder', identity: 'writes code', status: 'idle', last_output: 'ok', last_wake: past,
          tokens_total: 1234, rounds: 3, schedule: 'daily:09:00', next_wake: future,
          session: 'ibot:coder', work_dir: 'E:/repo/.icode/worktrees/x', branch: 'icode/ibot-coder-1',
          pending: 0, tokens_today: 23456, daily_budget: 600000,
        },
        { name: 'lead', identity: 'plans', status: 'stopped', last_output: '', last_wake: past, tokens_total: 0, rounds: 0 },
      ],
    }));
    render(<BotsPage />);
    // Give the poll a full cycle: an already-idle bot must stay silent.
    await new Promise((r) => setTimeout(r, 2600));
    expect(screen.queryByRole('status')).toBeNull();
  }, 10000);
});

describe('BotsPage AI forge', () => {
  it('posts the description and confirms the forged bot by name', async () => {
    const { calls } = stubApi(
      snapshot({ pending: [] }),
      {},
      { '/api/bots/create': { ok: true, bot: 'forged', path: 'C:/ibots/forged.md' } },
    );
    render(<BotsPage />);
    const input = await screen.findByPlaceholderText('bots.createPlaceholder');
    fireEvent.change(input, { target: { value: '一个专门写单元测试的 bot' } });
    fireEvent.click(screen.getByText('bots.create'));
    await waitFor(() => expect(posts(calls, '/api/bots/create').length).toBe(1));
    expect(posts(calls, '/api/bots/create')[0].body).toEqual({ description: '一个专门写单元测试的 bot' });
    // 成功回执点名新 bot，输入清空可继续描述下一个。
    expect(await screen.findByText('bots.created({"name":"forged"})')).toBeTruthy();
    expect((screen.getByPlaceholderText('bots.createPlaceholder') as HTMLInputElement).value).toBe('');
  });

  it('surfaces the backend error when forging fails', async () => {
    const { calls } = stubApi(
      snapshot({ pending: [] }),
      {},
      { '/api/bots/create': { ok: false, error: 'C:/ibots/forged.md 已存在：不覆盖已有文件' } },
    );
    render(<BotsPage />);
    fireEvent.change(await screen.findByPlaceholderText('bots.createPlaceholder'), {
      target: { value: '再来一个测试 bot' },
    });
    fireEvent.click(screen.getByText('bots.create'));
    await waitFor(() => expect(posts(calls, '/api/bots/create').length).toBe(1));
    // 失败要原样透出后端 error（同名冲突等），不能只说"失败"。
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.getByText(/已存在：不覆盖已有文件/)).toBeTruthy();
    // 草稿保留：换句话重试比重新打字友好。
    expect((screen.getByPlaceholderText('bots.createPlaceholder') as HTMLInputElement).value).toBe('再来一个测试 bot');
  });

  it('keeps the forge button off without a description', async () => {
    stubApi(snapshot({ pending: [] }));
    render(<BotsPage />);
    const button = (await screen.findByText('bots.create')).closest('button') as HTMLButtonElement;
    expect(button.disabled).toBe(true);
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
