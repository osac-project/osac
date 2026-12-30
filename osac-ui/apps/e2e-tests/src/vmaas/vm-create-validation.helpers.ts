/**
 * Pure helpers for the VM-10 negative-validation suite
 * (vm-create-validation.spec.ts): the DNS-label name contract, the
 * invalid-name case matrix, the wizard's inline-error and close helpers,
 * the CLI error parser, and the quota opt-in gate.
 *
 * Rules: the name contract mirrors the Yup schema in
 * libs/ui-components/src/validation/resource-name.ts and the server's
 * validateName regex — UI and server must reject the same five shapes;
 * the UI helpers accept only the wizard's documented UX signals (helper
 * text or a disabled submit), never a swallowed error; the quota gate
 * keeps every private-API mutation opt-in behind OSAC_QUOTA_TENANT.
 *
 * Consumed by vm-create-validation.spec.ts; the pure contracts (pattern,
 * name matrix, generated names, CLI parsing, parity rows, quota gate,
 * poll helpers) are pinned by helper-tests/vm-create-validation.helper.spec.ts.
 */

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

/**
 * The full DNS-label check behind the suite's shared contract: length
 * 1-63 plus the regex above. The UI's Yup schema enforces the same rules
 * in separate tests (see resourceNameSchema); this combines them so the
 * helper spec can pin both sides with one call.
 */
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

/**
 * One case per Yup test in resourceNameSchema — the five ways a VM name
 * can fail the shared contract. Each value also violates the server's
 * ^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$ validateName regex, so the UI and
 * the API reject the same cause for every entry.
 */
export const invalidVmNameCases: readonly InvalidVmNameCase[] = [
  {
    // Uppercase fails the Yup dns-label-charset test; the regex's
    // [a-z0-9-] class has no uppercase.
    reason: 'uppercase letters',
    value: 'MyVM-01',
    expectedUiError: /lowercase|a-z.*0-9.*hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    // A leading hyphen fails the Yup dns-label-leading-hyphen test; the
    // regex requires the first character to be [a-z0-9].
    reason: 'leading hyphen',
    value: '-bad',
    expectedUiError: /cannot start with a hyphen|leading hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    // A trailing hyphen fails the Yup dns-label-trailing-hyphen test; the
    // regex requires the last character to be [a-z0-9].
    reason: 'trailing hyphen',
    value: 'bad-',
    expectedUiError: /cannot end with a hyphen|trailing hyphen/i,
    expectedCliField: 'metadata.name',
  },
  {
    // 64 characters fail the Yup max(63) rule; the regex's middle is
    // bounded by {0,61}, so the whole name cannot exceed 63.
    reason: 'too long (64 chars)',
    value: `a${'b'.repeat(63)}`,
    expectedUiError: /at most 63/i,
    expectedCliField: 'metadata.name',
  },
  {
    // An underscore fails the same Yup dns-label-charset test as
    // uppercase; the regex class admits only lowercase letters, digits
    // and hyphens.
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

/**
 * Unique run-owned VM name: prefix + the worker's OSAC_E2E_INSTANCE + a
 * random suffix. Two workers or two runs can never collide, and every
 * generated name is itself a valid DNS label.
 */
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
 * Two quirks of the wizard route make this the only reliable exit:
 * the wizard runs at /catalog/vms/<id>/launch, a route the sidebar
 * cannot navigate away from (the nav click lands but the URL never
 * changes), so every journey that verifies the tenant VM list after a
 * rejected create must dismiss the wizard first; and a dirty wizard
 * blocks the Cancel navigation behind the leave-confirmation modal
 * ("Discard unsaved changes?"), so the discard is confirmed too.
 * No-op when the wizard is not open.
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

/**
 * The parsed shape of a failed CLI create: the gRPC code and its name, the
 * human-readable message, and the field the error points at when the
 * payload or message carries one.
 */
export interface ParsedCliError {
  /** gRPC status number (3, 6, 8, …); 0 when the CLI printed plain text. */
  readonly code: number;
  /** Canonical gRPC name for the code, or 'Unknown' for plain text. */
  readonly codeName: string;
  /** The error message exactly as the CLI reported it. */
  readonly message: string;
  /** The field the error names, e.g. metadata.name, when extractable. */
  readonly field?: string;
}

/** The gRPC codes the CLI/Connect stack actually produces, by name. */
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

/**
 * Poll the find callback until it reports the VM gone (undefined). Used
 * after a rejected create to prove the tenant settles without the VM,
 * tolerating the backend's eventual consistency.
 */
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

/**
 * Poll the find callback until it returns the VM's id — used after a
 * create to wait for eventual consistency before dependent assertions.
 */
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

/**
 * The suite's only opt-in switch: the quota journey runs when
 * OSAC_QUOTA_TENANT is set and is reported "Not run" otherwise. No other
 * variable gates it — the private quota API is driven through the
 * browser session's own cookies, so no extra credentials are needed.
 */
export const isQuotaTestConfigured = (): boolean => Boolean(process.env.OSAC_QUOTA_TENANT);

/**
 * Build a human-readable parity row for the test report: UI cause vs CLI cause.
 * Both should point to the same field/reason; exact wording need not match.
 */
export const buildParityRow = (uiMessage: string | undefined, cliError: ParsedCliError): string =>
  `UI: ${uiMessage ?? '(no helper text)'} | CLI: [${cliError.codeName} ${cliError.code}] ${cliError.message} (field=${cliError.field ?? '?'})`;
