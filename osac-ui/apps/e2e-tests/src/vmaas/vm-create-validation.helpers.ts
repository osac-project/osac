import { type Page, expect } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import { VmCreatePage } from '../../../../libs/locators/vms';

// ---------------------------------------------------------------------------
// DNS label validation — mirrors proto/metadata_type.proto and
// libs/ui-components/src/validation/resource-name.ts
// ---------------------------------------------------------------------------

/**
 * RFC 1123 DNS label: lowercase alphanumerics and hyphens, 1-63 chars,
 * must start and end with an alphanumeric.
 */
export const DNS_LABEL_PATTERN = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

export const isValidDnsLabel = (value: string): boolean =>
  value.length > 0 && value.length <= 63 && DNS_LABEL_PATTERN.test(value);

// ---------------------------------------------------------------------------
// Invalid name cases — one per Yup test in resourceNameSchema
// ---------------------------------------------------------------------------

export interface InvalidVmNameCase {
  /** Human-readable reason, used as test title suffix. */
  readonly reason: string;
  /** Value to type into the Name field. */
  readonly value: string;
  /** UI error substring expected from FormFieldHelper. */
  readonly expectedUiError: RegExp;
  /** CLI field that should be reported. */
  readonly expectedCliField: string;
}

export const invalidVmNameCases: readonly InvalidVmNameCase[] = [
  {
    reason: 'uppercase letters',
    value: 'MyVM-01',
    expectedUiError: /lowercase|a-z.*0-9.*hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    reason: 'leading hyphen',
    value: '-bad',
    expectedUiError: /cannot start with a hyphen|leading hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    reason: 'trailing hyphen',
    value: 'bad-',
    expectedUiError: /cannot end with a hyphen|trailing hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    reason: 'too long (64 chars)',
    value: `a${'b'.repeat(63)}`,
    expectedUiError: /at most 63/i,
    expectedCliField: 'metadata.name',
  },
  {
    reason: 'illegal underscore',
    value: 'bad_name',
    expectedUiError: /lowercase|a-z.*0-9.*hyphen/i,
    expectedCliField: 'metadata.name',
  },
] as const;

// ---------------------------------------------------------------------------
// Run-owned VM naming — isolated per Playwright worker via OSAC_E2E_INSTANCE
// ---------------------------------------------------------------------------

const INSTANCE_SUFFIX = process.env.OSAC_E2E_INSTANCE ?? '1';

export const generateValidationVmName = (prefix = 'vm-val'): string =>
  `${prefix}-${INSTANCE_SUFFIX}-${randomUUID().slice(0, 8).toLowerCase()}`;

// ---------------------------------------------------------------------------
// UI helpers — locate and assert the inline validation message
// ---------------------------------------------------------------------------

/** Locator for the Name field's inline error (helper text). */
export const getVmNameHelperErrorLocator = (page: Page) =>
  page.locator(...VmCreatePage.vmNameHelperError);

/**
 * Assert the VM wizard shows a validation error for the Name field that
 * matches the expected pattern, or that the Next/Create button is disabled
 * (both are valid UX signals for an invalid name).
 *
 * If helper text is visible but does not match the expected pattern, fails
 * fast instead of falling back to the disabled-button signal, which would
 * mask incorrect copy.
 */
export const expectVmNameValidationError = async (
  page: Page,
  expectedError: RegExp,
): Promise<void> => {
  const helperError = getVmNameHelperErrorLocator(page);
  const nextButton = page.getByRole(...VmCreatePage.next);
  const createButton = page.getByRole(...VmCreatePage.create);

  await expect
    .poll(
      async () => {
        const helperVisible = await helperError.isVisible().catch(() => false);
        if (helperVisible) {
          const text = (await helperError.textContent()) ?? '';
          if (expectedError.test(text)) {
            return 'helper';
          }
          return `mismatch:${text.slice(0, 200)}`;
        }
        const nextDisabled = await nextButton.isDisabled().catch(() => false);
        const createDisabled = await createButton.isDisabled().catch(() => false);
        if (nextDisabled || createDisabled) {
          return 'disabled';
        }
        return '';
      },
      { timeout: 5_000, intervals: [250, 500] },
    )
    .toMatch(/^(helper|disabled)$/);

  if (await helperError.isVisible().catch(() => false)) {
    await expect(helperError).toHaveText(expectedError);
  }
};

/**
 * Return the current validation message for the Name field, or undefined
 * when none is shown. Useful for table assertions of UI vs CLI parity.
 */
export const getVmNameValidationMessage = async (page: Page): Promise<string | undefined> => {
  const helperError = getVmNameHelperErrorLocator(page);
  if (!(await helperError.isVisible().catch(() => false))) {
    return undefined;
  }
  const text = await helperError.textContent();
  return text?.trim() || undefined;
};

/**
 * Close the VM create wizard through its footer Cancel button.
 *
 * The wizard runs at /catalog/vms/<id>/launch, a route the sidebar cannot
 * navigate away from (the nav click lands but the URL never changes), so
 * every journey that verifies the tenant VM list after a rejected create
 * must dismiss the wizard first. A dirty wizard blocks the Cancel
 * navigation behind the leave-confirmation modal ("Discard unsaved
 * changes?"), so the discard must be confirmed too. No-op when the wizard
 * is not open.
 */
export const closeCreateWizard = async (page: Page): Promise<void> => {
  const cancel = page.getByRole('button', { name: 'Cancel', exact: true });
  if (!(await cancel.isVisible().catch(() => false))) {
    return;
  }
  await cancel.click();

  const discard = page.getByRole('button', { name: 'Discard and close' });
  const sawConfirmation = await discard
    .waitFor({ state: 'visible', timeout: 5_000 })
    .then(() => true)
    .catch(() => false);
  if (sawConfirmation) {
    await discard.click();
  }

  await page.waitForURL((url) => !url.pathname.endsWith('/launch'), {
    timeout: 10_000,
  });
};

// ---------------------------------------------------------------------------
// CLI helpers — parse gRPC/CLI error payloads for field-level assertions
// ---------------------------------------------------------------------------

export interface ParsedCliError {
  readonly code: number;
  readonly codeName: string;
  readonly message: string;
  readonly field?: string;
}

const GRPC_CODE_NAMES: Record<number, string> = {
  3: 'InvalidArgument',
  5: 'NotFound',
  6: 'AlreadyExists',
  8: 'ResourceExhausted',
  9: 'FailedPrecondition',
};

/**
 * Parse the stderr/stdout JSON payload the `osac` CLI prints for a failed
 * `create computeinstance` call. Tolerates both top-level and nested
 * `error`/`details` shapes seen across CLI versions.
 */
export const parseCliError = (raw: string): ParsedCliError => {
  const trimmed = raw.trim();
  if (!trimmed) {
    return { code: 0, codeName: 'Unknown', message: '' };
  }

  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (typeof parsed === 'object' && parsed !== null) {
      const record = parsed as Record<string, unknown>;
      if (typeof record.code === 'number' && typeof record.message === 'string') {
        const details = Array.isArray(record.details) ? record.details : [];
        const field = extractFieldFromDetails(details) ?? extractFieldFromMessage(record.message);
        return {
          code: record.code,
          codeName: GRPC_CODE_NAMES[record.code] ?? `Code_${record.code}`,
          message: record.message,
          field,
        };
      }
      const nested = record.error as Record<string, unknown> | undefined;
      if (nested && typeof nested.code === 'number' && typeof nested.message === 'string') {
        const details = Array.isArray(nested.details) ? nested.details : [];
        return {
          code: nested.code,
          codeName: GRPC_CODE_NAMES[nested.code] ?? `Code_${nested.code}`,
          message: nested.message,
          field: extractFieldFromDetails(details) ?? extractFieldFromMessage(nested.message),
        };
      }
      if (typeof record.message === 'string') {
        return {
          code: typeof record.code === 'number' ? record.code : 0,
          codeName:
            typeof record.code === 'number'
              ? (GRPC_CODE_NAMES[record.code] ?? `Code_${record.code}`)
              : 'Unknown',
          message: record.message,
        };
      }
    }
  } catch {
    // Not JSON — treat as plain text CLI error.
  }

  return {
    code: 0,
    codeName: 'Unknown',
    message: trimmed,
    field: extractFieldFromMessage(trimmed),
  };
};

const extractFieldFromDetails = (details: unknown[]): string | undefined => {
  for (const entry of details) {
    if (typeof entry === 'object' && entry !== null) {
      const record = entry as Record<string, unknown>;
      if (typeof record.field === 'string' && record.field.length > 0) {
        return record.field;
      }
      const violations = record.fieldViolations as unknown[] | undefined;
      if (Array.isArray(violations)) {
        for (const v of violations) {
          if (
            typeof v === 'object' &&
            v !== null &&
            typeof (v as Record<string, unknown>).field === 'string'
          ) {
            return (v as Record<string, string>).field;
          }
        }
      }
    }
  }
  return undefined;
};

const extractFieldFromMessage = (message: string): string | undefined => {
  const fieldMatch =
    /field\s+'([^']+)'/i.exec(message) ??
    /\b(metadata\.name|spec\.instance_type|metadata\.project|spec\.boot_disk)\b/.exec(message);
  return fieldMatch?.[1];
};

// ---------------------------------------------------------------------------
// Duplicate helpers — poll CLI list for eventual consistency after create
// ---------------------------------------------------------------------------

export const pollForAbsentVm = async (
  findVm: (name: string) => Promise<string | undefined>,
  name: string,
  timeout = 15_000,
): Promise<void> => {
  await expect
    .poll(() => findVm(name), {
      message: `Wait for VM '${name}' to be absent`,
      timeout,
      intervals: [500, 1_000, 2_000],
    })
    .toBeUndefined();
};

export const pollForPresentVm = async (
  findVm: (name: string) => Promise<string | undefined>,
  name: string,
  timeout = 30_000,
): Promise<string> => {
  let found: string | undefined;
  await expect
    .poll(
      async () => {
        found = await findVm(name);
        return found ? 'present' : '';
      },
      { message: `Wait for VM '${name}' to appear`, timeout, intervals: [1_000, 2_000] },
    )
    .toBe('present');
  return found as string;
};

// ---------------------------------------------------------------------------
// Quota helpers — opt-in via env; no private API mutation when not configured
// ---------------------------------------------------------------------------

export const isQuotaTestConfigured = (): boolean => Boolean(process.env.OSAC_QUOTA_TENANT);

/**
 * Build a human-readable parity row for the test report: UI cause vs CLI cause.
 * Both should point to the same field/reason; exact wording need not match.
 */
export const buildParityRow = (uiMessage: string | undefined, cliError: ParsedCliError): string =>
  `UI: ${uiMessage ?? '(no helper text)'} | CLI: [${cliError.codeName} ${cliError.code}] ${cliError.message} (field=${cliError.field ?? '?'})`;
