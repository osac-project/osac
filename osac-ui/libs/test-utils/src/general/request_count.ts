import { type Page } from '@playwright/test';

/** Count requests matching a service pattern from now on; call the result later. */
export const countMatchingRequests = (page: Page, pattern: RegExp): (() => number) => {
  let count = 0;
  page.on('request', (request) => {
    if (pattern.test(request.url())) {
      count += 1;
    }
  });
  return () => count;
};
