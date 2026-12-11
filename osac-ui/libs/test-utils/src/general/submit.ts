import { type Page, type Response } from '@playwright/test';

/**
 * Click a submit control and return its response, observing both operations from
 * the start. Playwright cannot cancel `waitForResponse`, so a click failure races
 * the pending outcome for a short fixed window and surfaces the click error; the
 * pending wait stays handled and cannot fail the run.
 */
export const submitAndReadResponse = async <T>(
  click: () => Promise<void>,
  responseOutcome: Promise<{ response: T } | { error: unknown }>,
  noResponseMessage: string,
  clickFailureWindowMs = 1_000,
): Promise<T> => {
  let clickError: unknown;
  try {
    await click();
  } catch (error) {
    clickError = error;
  }
  if (clickError) {
    await Promise.race([
      responseOutcome,
      new Promise((resolve) => setTimeout(resolve, clickFailureWindowMs)),
    ]);
    throw clickError instanceof Error ? clickError : new Error('The submit click failed.');
  }

  const outcome = await responseOutcome;
  if ('error' in outcome) {
    throw new Error(noResponseMessage);
  }
  return outcome.response;
};

/** Wait for one matching response while a click is in flight. */
export const clickAndAwaitResponse = async (
  page: Page,
  click: () => Promise<void>,
  urlPattern: RegExp,
  noResponseMessage: string,
  timeoutMs = 60_000,
): Promise<Response> => {
  const responseOutcome = page.waitForResponse(urlPattern, { timeout: timeoutMs }).then(
    (response) => ({ response }),
    (error: unknown) => ({ error }),
  );
  return submitAndReadResponse<Response>(click, responseOutcome, noResponseMessage);
};
