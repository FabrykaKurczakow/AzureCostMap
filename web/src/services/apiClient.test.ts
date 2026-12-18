import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiError, getJSON, isNoCostData } from '@/services/apiClient';

function stubFetch(body: string, init: ResponseInit): ReturnType<typeof vi.fn> {
  const fn = vi.fn(() => Promise.resolve(new Response(body, init)));
  vi.stubGlobal('fetch', fn);
  return fn;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('getJSON', () => {
  it('builds the query with URLSearchParams on a relative path', async () => {
    const fn = stubFetch('{"name":"t","amount":1}', { status: 200 });
    await expect(getJSON('/api/tree', { month: '2026-11' })).resolves.toEqual({
      name: 't',
      amount: 1,
    });
    expect(fn).toHaveBeenCalledWith('/api/tree?month=2026-11');
  });

  it('reports the HTTP status and the server error', async () => {
    stubFetch('{"error":"invalid month (want YYYY-MM)"}', {
      status: 400,
      statusText: 'Bad Request',
    });
    const err = await getJSON('/api/tree').catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 400, message: 'HTTP 400: invalid month (want YYYY-MM)' });
  });

  it('falls back to statusText, then "request failed", for a non-JSON error body', async () => {
    stubFetch('<html>bad gateway</html>', { status: 502, statusText: 'Bad Gateway' });
    await expect(getJSON('/api/tree')).rejects.toThrow('HTTP 502: Bad Gateway');
    stubFetch('', { status: 503 });
    await expect(getJSON('/api/tree')).rejects.toThrow('HTTP 503: request failed');
  });

  it('rejects a 200 with a non-JSON body', async () => {
    stubFetch('not json', { status: 200 });
    await expect(getJSON('/api/tree')).rejects.toThrow('malformed response (expected JSON)');
  });
});

describe('isNoCostData', () => {
  const MSG = 'no billing currency recorded: run sync --month YYYY-MM';
  const fetchError = (): Promise<unknown> => getJSON('/api/trend').catch((e: unknown) => e);

  it('is true for a 404 whose body carries code "no_cost_data"; the code rides on ApiError', async () => {
    stubFetch(JSON.stringify({ error: MSG, code: 'no_cost_data' }), { status: 404 });
    const err = await fetchError();
    expect(err).toMatchObject({ status: 404, code: 'no_cost_data', message: `HTTP 404: ${MSG}` });
    expect(isNoCostData(err)).toBe(true);
  });

  it('is false without the code, even with the same message, and for any other status', async () => {
    stubFetch(JSON.stringify({ error: MSG }), { status: 404 });
    const noCode = await fetchError();
    expect(noCode).toMatchObject({ status: 404, code: undefined });
    expect(isNoCostData(noCode)).toBe(false);
    stubFetch(JSON.stringify({ error: MSG, code: 'no_cost_data' }), { status: 500 });
    expect(isNoCostData(await fetchError())).toBe(false);
    expect(isNoCostData(new ApiError(404, 'HTTP 404: month not synced: 2026-11'))).toBe(false);
    expect(isNoCostData(new ApiError(404, 'HTTP 404: Not Found', 'other'))).toBe(false);
    expect(isNoCostData(new Error(MSG))).toBe(false);
    expect(isNoCostData(null)).toBe(false);
  });
});
