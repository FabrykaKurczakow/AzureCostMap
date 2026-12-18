/** A failed API call. `message` is the user-facing text after "Failed to load: ". */
export class ApiError extends Error {
  readonly status: number;
  /** The body's machine-readable `code`, when the server sent one. */
  readonly code: string | undefined;

  constructor(status: number, message: string, code?: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
  }
}

/**
 * The 404 every /api route except healthz answers before the first cost sync, marked by Go's
 * `code: "no_cost_data"` (codeNoCostData, internal/adapter/inbound/http/handler.go).
 */
export function isNoCostData(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404 && error.code === 'no_cost_data';
}

/** A non-empty string field of an error body, else undefined. */
function bodyField(body: unknown, key: 'error' | 'code'): string | undefined {
  if (typeof body === 'object' && body !== null && key in body) {
    const value: unknown = Reflect.get(body, key);
    if (typeof value === 'string' && value !== '') return value;
  }
  return undefined;
}

/**
 * GETs a same-origin `/api/...` path and parses the JSON defensively: a non-JSON body
 * (proxy 502, empty body) surfaces the real HTTP status, not a SyntaxError.
 */
export async function getJSON<T>(path: string, params?: Record<string, string>): Promise<T> {
  const url = params ? `${path}?${new URLSearchParams(params).toString()}` : path;
  const resp = await fetch(url);
  const body: unknown = await resp.json().catch(() => null);
  if (!resp.ok) {
    const detail = bodyField(body, 'error') ?? (resp.statusText || 'request failed');
    throw new ApiError(resp.status, `HTTP ${resp.status}: ${detail}`, bodyField(body, 'code'));
  }
  if (!body) {
    throw new ApiError(resp.status, 'malformed response (expected JSON)');
  }
  // The Go handler struct is the contract; no runtime schema check.
  return body as T;
}
