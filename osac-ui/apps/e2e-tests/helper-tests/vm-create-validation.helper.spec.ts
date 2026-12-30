import { expect, test } from '@playwright/test';

import {
  DNS_LABEL_PATTERN,
  buildParityRow,
  generateValidationVmName,
  invalidVmNameCases,
  isQuotaTestConfigured,
  isValidDnsLabel,
  parseCliError,
  pollForAbsentVm,
  pollForPresentVm,
} from '../src/vmaas/vm-create-validation.helpers';

/**
 * Hermetic regression tests for the VM-10 helper contracts (no cluster,
 * no page): DNS_LABEL_PATTERN and isValidDnsLabel mirror the Yup schema
 * and the server regex; invalidVmNameCases covers every Yup branch;
 * generateValidationVmName yields unique valid labels;
 * parseCliError tolerates every CLI error shape; buildParityRow formats
 * the parity report row; isQuotaTestConfigured honors OSAC_QUOTA_TENANT;
 * and the poll helpers settle on mocked find callbacks.
 */

// ---------------------------------------------------------------------------
// Pure helpers — no Playwright page needed
// ---------------------------------------------------------------------------

test('DNS label pattern matches proto metadata.name validation', () => {
  expect(DNS_LABEL_PATTERN.test('a')).toBe(true);
  expect(DNS_LABEL_PATTERN.test('vm-val-1')).toBe(true);
  expect(DNS_LABEL_PATTERN.test('abc123')).toBe(true);
  expect(DNS_LABEL_PATTERN.test('MyVM-01')).toBe(false);
  expect(DNS_LABEL_PATTERN.test('-bad')).toBe(false);
  expect(DNS_LABEL_PATTERN.test('bad-')).toBe(false);
  expect(DNS_LABEL_PATTERN.test('bad_name')).toBe(false);
  expect(DNS_LABEL_PATTERN.test('')).toBe(false);
});

test('isValidDnsLabel mirrors resourceNameSchema rules', () => {
  expect(isValidDnsLabel('valid-name-123')).toBe(true);
  expect(isValidDnsLabel('a')).toBe(true);
  expect(isValidDnsLabel('MyVM-01')).toBe(false);
  expect(isValidDnsLabel('-bad')).toBe(false);
  expect(isValidDnsLabel('bad-')).toBe(false);
  expect(isValidDnsLabel('bad_name')).toBe(false);
  expect(isValidDnsLabel('')).toBe(false);
  expect(isValidDnsLabel('a'.repeat(63))).toBe(true);
  expect(isValidDnsLabel('a'.repeat(64))).toBe(false);
  expect(isValidDnsLabel('a' + 'b'.repeat(63))).toBe(false);
});

test('invalidVmNameCases matrix covers all Yup branches and has 5 entries', () => {
  expect(invalidVmNameCases).toHaveLength(5);
  const reasons = invalidVmNameCases.map((c) => c.reason);
  expect(reasons).toEqual([
    'uppercase letters',
    'leading hyphen',
    'trailing hyphen',
    'too long (64 chars)',
    'illegal underscore',
  ]);
  for (const c of invalidVmNameCases) {
    expect(isValidDnsLabel(c.value)).toBe(false);
    expect(c.expectedCliField).toBe('metadata.name');
    expect(c.expectedUiError).toBeInstanceOf(RegExp);
  }
});

test('generateValidationVmName produces unique, valid DNS labels with instance suffix', () => {
  const names = new Set<string>();
  for (let i = 0; i < 5; i++) {
    const name = generateValidationVmName();
    expect(name).toMatch(/^vm-val-[^-]+-[a-f0-9]{8}$/);
    expect(isValidDnsLabel(name)).toBe(true);
    names.add(name);
  }
  expect(names.size).toBe(5);
});

test('parseCliError handles gRPC JSON with code and field details', () => {
  const raw = JSON.stringify({
    code: 3,
    message: "field 'metadata.name' must be a valid DNS label",
    details: [{ field: 'metadata.name', description: 'invalid' }],
  });
  const parsed = parseCliError(raw);
  expect(parsed.code).toBe(3);
  expect(parsed.codeName).toBe('InvalidArgument');
  expect(parsed.field).toBe('metadata.name');
  expect(parsed.message).toContain('metadata.name');
});

test('parseCliError handles wrapped error shape', () => {
  const raw = JSON.stringify({
    error: { code: 6, message: "compute instance 'dup' already exists" },
  });
  const parsed = parseCliError(raw);
  expect(parsed.code).toBe(6);
  expect(parsed.codeName).toBe('AlreadyExists');
});

test('parseCliError handles plain text and empty input', () => {
  expect(parseCliError('')).toEqual({ code: 0, codeName: 'Unknown', message: '' });
  const plain = "rpc error: code = InvalidArgument desc = field 'metadata.name' is invalid";
  const parsed = parseCliError(plain);
  expect(parsed.message).toBe(plain);
  expect(parsed.field).toBe('metadata.name');
});

test('parseCliError extracts AlreadyExists field from message', () => {
  const raw = JSON.stringify({ code: 6, message: "already exists: metadata.name 'dup'" });
  const parsed = parseCliError(raw);
  expect(parsed.code).toBe(6);
  expect(parsed.field).toBe('metadata.name');
});

test('buildParityRow formats UI and CLI causes for report', () => {
  const row = buildParityRow('Name must only contain lowercase letters', {
    code: 3,
    codeName: 'InvalidArgument',
    message: "field 'metadata.name' must be a valid DNS label",
    field: 'metadata.name',
  });
  expect(row).toContain('UI:');
  expect(row).toContain('CLI:');
  expect(row).toContain('InvalidArgument');
  expect(row).toContain('metadata.name');
});

test('isQuotaTestConfigured respects env vars', () => {
  const originalTenant = process.env.OSAC_QUOTA_TENANT;
  try {
    delete process.env.OSAC_QUOTA_TENANT;
    // The quota path drives the private API through the browser session, so
    // only the tenant opt-in variable is required.
    expect(isQuotaTestConfigured()).toBe(false);
    process.env.OSAC_QUOTA_TENANT = 'test-tenant';
    expect(isQuotaTestConfigured()).toBe(true);
  } finally {
    if (originalTenant === undefined) {
      delete process.env.OSAC_QUOTA_TENANT;
    } else {
      process.env.OSAC_QUOTA_TENANT = originalTenant;
    }
  }
});

// ---------------------------------------------------------------------------
// Poll helpers — hermetic with mock find functions
// ---------------------------------------------------------------------------

test('pollForAbsentVm resolves when VM disappears', async () => {
  let calls = 0;
  const findVm = (): Promise<string | undefined> => {
    calls++;
    return Promise.resolve(calls < 2 ? 'still-there' : undefined);
  };
  await pollForAbsentVm(findVm, 'test-vm', 5_000);
  expect(calls).toBeGreaterThanOrEqual(2);
});

test('pollForPresentVm resolves when VM appears', async () => {
  let calls = 0;
  const findVm = (): Promise<string | undefined> => {
    calls++;
    return Promise.resolve(calls < 2 ? undefined : 'found-id');
  };
  const id = await pollForPresentVm(findVm, 'test-vm', 5_000);
  expect(id).toBe('found-id');
  expect(calls).toBeGreaterThanOrEqual(2);
});
