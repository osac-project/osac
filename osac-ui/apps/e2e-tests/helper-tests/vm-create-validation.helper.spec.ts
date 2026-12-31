import { type Page, expect, test } from '@playwright/test';

import { apiResponse, fakeApiPage } from './fixtures/api-page';
import {
  DNS_LABEL_PATTERN,
  type PendingQuotaRestore,
  buildParityRow,
  buildQuotaRestorePayload,
  expectWizardSubmissionError,
  findCreatedQuotaLimits,
  findVmIdViaApi,
  generateValidationVmName,
  invalidVmNameCases,
  isQuotaTestConfigured,
  isValidDnsLabel,
  parseCliError,
  parseQuotaLimitValue,
  pollForAbsentVm,
  pollForPresentVm,
  reconcileCreatedQuotaLimits,
} from '../src/vmaas/vm-create-validation.helpers';

/**
 * Hermetic regression tests for the VM-10 helper contracts (no cluster):
 * DNS_LABEL_PATTERN and isValidDnsLabel mirror the Yup schema
 * and the server regex; invalidVmNameCases covers every Yup branch;
 * generateValidationVmName yields unique valid labels;
 * parseCliError tolerates every CLI error shape; buildParityRow formats
 * the parity report row; isQuotaTestConfigured honors OSAC_QUOTA_TENANT;
 * and the poll helpers settle on mocked find callbacks.
 *
 * The API lookups (findVmIdViaApi, findCreatedQuotaLimits,
 * reconcileCreatedQuotaLimits) run against canned responses on fake
 * pages — browser route interception cannot mock page.request — and pin
 * the fail-closed contract: absence is decided by a well-formed payload,
 * never by a lookup failure or malformed body. parseQuotaLimitValue and
 * buildQuotaRestorePayload pin the exact-int64 quota restore contract,
 * and expectWizardSubmissionError pins the scoped submission-alert
 * assertion against the wizard footer's PatternFly DOM.
 */

/** A pre-recorded created-limit record, as the quota journey writes it. */
const createdQuotaRecord: Extract<PendingQuotaRestore, { kind: 'created' }> = {
  kind: 'created',
  limitName: 'limit-compute-vcpus-0123abcd',
  tenant: 'tenant-1',
  project: '',
  dimension: 'compute.vcpus',
};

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

// ---------------------------------------------------------------------------
// findVmIdViaApi — the CLI-free existence oracle fails closed
// ---------------------------------------------------------------------------

test('findVmIdViaApi returns the id of the exact name match', async () => {
  const body = {
    items: [
      { id: 'other-1', metadata: { name: 'other-vm' } },
      { id: 'vm-1', metadata: { name: 'test-vm' } },
    ],
  };
  await expect(findVmIdViaApi(fakeApiPage(200, body), 'test-vm')).resolves.toBe('vm-1');
});

test('findVmIdViaApi treats a typed empty list as absence', async () => {
  await expect(
    findVmIdViaApi(fakeApiPage(200, { size: 0, total: 0, items: [] }), 'test-vm'),
  ).resolves.toBeUndefined();
  // Protobuf JSON omits an empty repeated field: a missing items array is
  // a valid empty result, not a malformed one.
  await expect(findVmIdViaApi(fakeApiPage(200, {}), 'test-vm')).resolves.toBeUndefined();
});

test('findVmIdViaApi fails closed on lookup errors and malformed payloads', async () => {
  for (const [status, body] of [
    [500, {}],
    [403, {}],
    [200, []],
    [200, null],
    [200, { items: 'invalid' }],
    // A name match without a usable id cannot identify the VM.
    [200, { items: [{ metadata: { name: 'test-vm' } }] }],
  ] as const) {
    await expect(findVmIdViaApi(fakeApiPage(status, body), 'test-vm')).rejects.toThrow();
  }
  // A response whose JSON cannot be parsed must never read as absence.
  await expect(
    findVmIdViaApi(fakeApiPage(200, Promise.reject(new Error('invalid JSON'))), 'test-vm'),
  ).rejects.toThrow('invalid JSON');
});

// ---------------------------------------------------------------------------
// Quota restore contract — exact int64 strings through both restore paths
// ---------------------------------------------------------------------------

test('parseQuotaLimitValue preserves exact int64 strings beyond 2^53', () => {
  expect(parseQuotaLimitValue('0')).toBe('0');
  expect(parseQuotaLimitValue('10000')).toBe('10000');
  // 2^53 + 1: a Number() conversion would rewrite this to 9007199254740992.
  expect(parseQuotaLimitValue('9007199254740993')).toBe('9007199254740993');
  // The int64 maximum survives exactly; Number() would round it out of range.
  expect(parseQuotaLimitValue('9223372036854775807')).toBe('9223372036854775807');
});

test('parseQuotaLimitValue accepts only safe nonnegative integers from JSON numbers', () => {
  expect(parseQuotaLimitValue(42)).toBe('42');
  expect(parseQuotaLimitValue(0)).toBe('0');
  expect(parseQuotaLimitValue(9007199254740991)).toBe('9007199254740991');
  for (const unsafe of [-1, 0.5, NaN, Infinity, 9007199254740992, 1e21]) {
    expect(() => parseQuotaLimitValue(unsafe)).toThrow('not a valid nonnegative int64');
  }
});

test('parseQuotaLimitValue rejects malformed, negative, fractional and out-of-range values', () => {
  for (const malformed of [
    '',
    '-1',
    '1.5',
    'abc',
    '1e3',
    '007',
    ' 1',
    // int64 maximum + 1 and a 20-digit value are out of range.
    '9223372036854775808',
    '99999999999999999999',
    null,
    undefined,
    {},
    [],
    true,
  ]) {
    expect(() => parseQuotaLimitValue(malformed)).toThrow('not a valid nonnegative int64');
  }
});

test('buildQuotaRestorePayload keeps the exact string and the spec.value mask', () => {
  expect(buildQuotaRestorePayload('limit-1', '9223372036854775807')).toEqual({
    object: { id: 'limit-1', spec: { value: '9223372036854775807' } },
    updateMask: 'spec.value',
  });
});

// ---------------------------------------------------------------------------
// Quota reconcile — a created limit whose response was lost
// ---------------------------------------------------------------------------

test('findCreatedQuotaLimits returns only the exact run-owned identity', async () => {
  const body = {
    items: [
      // Same run-owned name in another tenant: never ours to delete.
      {
        id: 'other-1',
        metadata: { name: 'limit-compute-vcpus-0123abcd', tenant: 'tenant-2', project: '' },
        spec: { dimension: 'compute.vcpus' },
      },
      // Same name and tenant but a different dimension.
      {
        id: 'other-2',
        metadata: { name: 'limit-compute-vcpus-0123abcd', tenant: 'tenant-1', project: '' },
        spec: { dimension: 'storage.fast.gib' },
      },
      {
        id: 'limit-1',
        metadata: { name: 'limit-compute-vcpus-0123abcd', tenant: 'tenant-1', project: '' },
        spec: { dimension: 'compute.vcpus' },
      },
    ],
  };
  await expect(findCreatedQuotaLimits(fakeApiPage(200, body), createdQuotaRecord)).resolves.toEqual(
    ['limit-1'],
  );
});

test('findCreatedQuotaLimits treats a typed empty list as absence', async () => {
  await expect(
    findCreatedQuotaLimits(fakeApiPage(200, { size: 0, total: 0, items: [] }), createdQuotaRecord),
  ).resolves.toEqual([]);
  await expect(findCreatedQuotaLimits(fakeApiPage(200, {}), createdQuotaRecord)).resolves.toEqual(
    [],
  );
});

test('findCreatedQuotaLimits fails closed on lookup errors and malformed payloads', async () => {
  for (const [status, body] of [
    [500, {}],
    [403, {}],
    [200, []],
    [200, null],
    [200, { items: 'invalid' }],
    // An exact identity match without a usable id cannot be deleted.
    [
      200,
      {
        items: [
          {
            metadata: {
              name: 'limit-compute-vcpus-0123abcd',
              tenant: 'tenant-1',
              project: '',
            },
            spec: { dimension: 'compute.vcpus' },
          },
        ],
      },
    ],
  ] as const) {
    await expect(
      findCreatedQuotaLimits(fakeApiPage(status, body), createdQuotaRecord),
    ).rejects.toThrow();
  }
});

test('reconcileCreatedQuotaLimits retries until a lost-response create appears', async () => {
  let calls = 0;
  const page = {
    url: () => 'http://example.test/vms',
    request: {
      post: () => {
        calls += 1;
        return Promise.resolve(
          apiResponse(
            200,
            calls < 2
              ? {}
              : {
                  items: [
                    {
                      id: 'limit-1',
                      metadata: {
                        name: 'limit-compute-vcpus-0123abcd',
                        tenant: 'tenant-1',
                        project: '',
                      },
                      spec: { dimension: 'compute.vcpus' },
                    },
                  ],
                },
          ),
        );
      },
    },
  } as unknown as Page;
  const ids = await reconcileCreatedQuotaLimits(page, createdQuotaRecord, 10_000);
  expect(ids).toEqual(['limit-1']);
  expect(calls).toBe(2);
});

test('reconcileCreatedQuotaLimits stops at the bounded window when nothing appears', async () => {
  let calls = 0;
  const page = {
    url: () => 'http://example.test/vms',
    request: {
      post: () => {
        calls += 1;
        return Promise.resolve(apiResponse(200, {}));
      },
    },
  } as unknown as Page;
  // A zero window performs exactly one lookup: bounded, no unbounded poll.
  const ids = await reconcileCreatedQuotaLimits(page, createdQuotaRecord, 0);
  expect(ids).toEqual([]);
  expect(calls).toBe(1);
});

test('reconcileCreatedQuotaLimits propagates lookup failures as errors, not absence', async () => {
  await expect(
    reconcileCreatedQuotaLimits(fakeApiPage(500, {}), createdQuotaRecord, 0),
  ).rejects.toThrow('Quota limit list request failed');
});

// ---------------------------------------------------------------------------
// Wizard submission error — scoped to the footer's inline danger alert
// ---------------------------------------------------------------------------

const wizardFooter = (body: string): string => `<div class="pf-v6-c-wizard__footer">${body}</div>`;

test('expectWizardSubmissionError passes on a visible quota submission alert', async ({ page }) => {
  await page.setContent(
    wizardFooter(`<div class="pf-v6-c-alert pf-m-danger pf-m-inline">
      <h4 class="pf-v6-c-alert__title"><span class="pf-v6-screen-reader">Danger alert:</span> Failed to create resource</h4>
      <div class="pf-v6-c-alert__description">The tenant quota for compute.vcpus is exhausted</div>
    </div>`),
  );
  await expectWizardSubmissionError(page, /quota/i, 2_000);
});

test('expectWizardSubmissionError fails when only the vm-quota name is rendered', async ({
  page,
}) => {
  // The review step renders the requested VM name; the old unscoped
  // /quota/i text search matched it with no error rendered at all.
  await page.setContent(
    wizardFooter('<div class="pf-v6-c-description-list"><dd>vm-quota-19-0123456a</dd></div>'),
  );
  await expect(expectWizardSubmissionError(page, /quota/i, 1_000)).rejects.toThrow();
});

test('expectWizardSubmissionError fails on an unrelated submission alert', async ({ page }) => {
  await page.setContent(
    wizardFooter(`<div class="pf-v6-c-alert pf-m-danger pf-m-inline">
      <h4 class="pf-v6-c-alert__title">Failed to create resource</h4>
      <div class="pf-v6-c-alert__description">A VM with this name already exists</div>
    </div>`),
  );
  await expect(expectWizardSubmissionError(page, /quota/i, 1_000)).rejects.toThrow();
});
