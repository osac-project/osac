import { type Page } from '@playwright/test';

interface ConnectResponse {
  status: number;
  body: string;
}

/** POST a Connect JSON request through the browser session, bounded by a budget. */
export const connectRequest = async (
  page: Page,
  path: string,
  body: unknown,
  timeoutMs: number,
): Promise<ConnectResponse> =>
  (await page.evaluate(
    async ({ url, request, budget }) => {
      const controller = new AbortController();
      const timer = setTimeout(() => controller.abort(), budget);
      try {
        const response = await fetch(url, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Connect-Protocol-Version': '1' },
          body: JSON.stringify(request),
          signal: controller.signal,
        });
        return { status: response.status, body: await response.text() };
      } finally {
        clearTimeout(timer);
      }
    },
    { url: path, request: body, budget: timeoutMs },
  )) as ConnectResponse;

/** POST a Connect JSON request through the browser session and return the body. */
export const connectPost = async <T>(
  page: Page,
  path: string,
  body: unknown,
  timeoutMs = 30_000,
): Promise<T> => {
  const response = await connectRequest(page, path, body, timeoutMs);
  if (response.status < 200 || response.status >= 300) {
    throw new Error(`${path} returned HTTP ${response.status}`);
  }
  return JSON.parse(response.body) as T;
};

/** Whether a resource id still exists, via the service's Get call. */
export const resourceExistsById = async (
  page: Page,
  path: string,
  id: string,
  timeoutMs = 30_000,
): Promise<boolean> => {
  const response = await connectRequest(page, path, { id }, timeoutMs);
  if (response.status === 404 || /"code"\s*:\s*"not_found"/.test(response.body)) {
    return false;
  }
  if (response.status !== 200) {
    throw new Error(`${path} returned HTTP ${response.status}`);
  }
  return true;
};

/**
 * Walk every page of a Connect list response through the browser session. The
 * budget bounds each request, so a stalled response cannot outlive the caller's
 * deadline.
 */
export const listConnectPages = async <T>(
  page: Page,
  path: string,
  request: Record<string, unknown> = {},
  timeoutMs = 30_000,
): Promise<T[]> => {
  const pageSize = 100;
  const deadline = Date.now() + timeoutMs;
  const items: T[] = [];
  let offset = 0;

  for (;;) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) {
      throw new Error(`Timed out after ${timeoutMs / 1_000}s while listing ${path}.`);
    }
    const body = await connectPost<{ items?: T[]; total?: number }>(
      page,
      path,
      { ...request, limit: pageSize, offset },
      remaining,
    );
    const pageItems = body.items ?? [];
    items.push(...pageItems);
    offset += pageItems.length;
    if (pageItems.length === 0 || (typeof body.total === 'number' && offset >= body.total)) {
      return items;
    }
  }
};
