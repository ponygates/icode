// Permission responses are control-plane writes: a transport error or non-2xx
// response must be visible to the caller so the approval modal stays retryable.
async function postJSON(base: string, path: string, body: unknown, fetchImpl: typeof fetch): Promise<void> {
  const response = await fetchImpl(`${base}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!response.ok) {
    let detail = '';
    try { detail = (await response.json()).error || ''; } catch { /* non-JSON error */ }
    throw new Error(detail || `${path} failed (${response.status})`);
  }
}

export function apiAllowSessionTool(
  base: string,
  sessionId: string,
  tool: string,
  fetchImpl: typeof fetch = fetch,
): Promise<void> {
  return postJSON(base, '/api/permission/allow-tool', { session_id: sessionId, tool }, fetchImpl);
}

export function apiRespondPermission(
  base: string,
  requestId: string,
  decision: string,
  fetchImpl: typeof fetch = fetch,
): Promise<void> {
  return postJSON(base, '/api/permission/respond', { request_id: requestId, decision }, fetchImpl);
}
