import { type Locator, type Page, expect } from '@playwright/test';

export type SettledListState = 'empty' | 'error' | 'table';

/**
 * Switch a list page to list view when its switcher is present. A page in an
 * error state has no switcher, so a missing toggle is not an error.
 */
export const selectListView = async (page: Page): Promise<void> => {
  const toggle = page.locator('#list-view');
  if ((await toggle.count()) === 0) {
    return;
  }
  if ((await toggle.getAttribute('aria-pressed')) === 'true') {
    return;
  }
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-pressed', 'true');
};

interface SettledListOptions {
  table: () => Locator;
  loadError: () => Locator;
  emptyState: () => Locator;
  filteredEmptyState?: () => Locator;
  message: string;
}

/**
 * Wait until a list settles on rows, an empty state, or an error. Callers that
 * need "this resource is absent" must reject the error state: a failed list is
 * not evidence of absence.
 */
export const waitForSettledList = async (
  page: Page,
  options: SettledListOptions,
): Promise<SettledListState> => {
  await selectListView(page);

  const readState = async (): Promise<SettledListState | 'loading'> => {
    if ((await options.loadError().count()) > 0) {
      return 'error';
    }
    if ((await options.table().count()) > 0) {
      return 'table';
    }
    if ((await options.emptyState().count()) > 0) {
      return 'empty';
    }
    if (options.filteredEmptyState && (await options.filteredEmptyState().count()) > 0) {
      return 'empty';
    }
    return 'loading';
  };

  let settled: SettledListState | 'loading' = 'loading';
  await expect
    .poll(
      async () => {
        settled = await readState();
        return settled;
      },
      { timeout: 30_000, intervals: [250, 500, 1_000], message: options.message },
    )
    .not.toBe('loading');

  if (settled === 'loading') {
    throw new Error(options.message);
  }
  return settled;
};
