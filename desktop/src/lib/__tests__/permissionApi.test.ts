import { describe, expect, it, vi } from 'vitest';
import { apiAllowSessionTool, apiRespondPermission } from '../permissionApi';

describe('permission API failures', () => {
  it('posts the decision and succeeds only on 2xx', async () => {
    const fetchImpl = vi.fn().mockResolvedValue({ ok: true, status: 200 } as Response);
    await apiRespondPermission('http://x', 'req-1', 'allow', fetchImpl);
    expect(fetchImpl).toHaveBeenCalledWith('http://x/api/permission/respond', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ request_id: 'req-1', decision: 'allow' }),
    });
  });

  it('rejects network failures so the approval remains retryable', async () => {
    const fetchImpl = vi.fn().mockRejectedValue(new TypeError('offline'));
    await expect(apiRespondPermission('http://x', 'req-1', 'deny', fetchImpl)).rejects.toThrow('offline');
  });

  it('rejects non-2xx responses with the server detail', async () => {
    const fetchImpl = vi.fn().mockResolvedValue({
      ok: false, status: 503, json: async () => ({ error: 'engine unavailable' }),
    } as Response);
    await expect(apiAllowSessionTool('http://x', 's1', 'bash', fetchImpl)).rejects.toThrow('engine unavailable');
  });
});
