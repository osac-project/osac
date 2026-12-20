import { type Page } from '@playwright/test';

/**
 * Bind a delete to the resource this run recorded: intercept the outgoing
 * request and block it when it targets a different id. Returns the block reason
 * when a request was aborted.
 */
export const withDeleteGuard = async (
  page: Page,
  routePattern: RegExp,
  expectedId: string | undefined,
  action: () => Promise<void>,
): Promise<string | undefined> => {
  if (!expectedId) {
    await action();
    return undefined;
  }
  let blocked: string | undefined;
  await page.route(routePattern, async (route) => {
    let sentId: string | undefined;
    try {
      sentId = (JSON.parse(route.request().postData() ?? '{}') as { id?: string }).id;
    } catch {
      sentId = undefined;
    }
    if (sentId !== expectedId) {
      blocked = `Delete request targeted ${sentId ?? 'no id'}, expected ${expectedId}; the request was blocked.`;
      await route.abort();
      return;
    }
    await route.continue();
  });
  try {
    await action();
  } finally {
    await page.unroute(routePattern);
  }
  return blocked;
};
