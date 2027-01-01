import { defineConfig, devices } from '@playwright/test';
import { randomUUID } from 'node:crypto';
import fs from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { AUTH_FILE } from './src/auth-file';
import '../../libs/test-utils/src/general/suppress_sensitive_snapshots';
import {
  readVmaasFullFlowRunState,
  writeVmaasFullFlowRunState,
} from '../e2e-tests/src/shared/run_state';

const baseURL = process.env.OSAC_UI_BASE_URL;
if (!baseURL) {
  throw new Error('OSAC_UI_BASE_URL must be set to the URL of a running osac-ui instance.');
}
// Diagnostics below never interpolate the raw value — a malformed OSAC_UI_BASE_URL
// can carry embedded credentials or an internal hostname that shouldn't land
// in CI logs.
const invalidBaseURLError = new Error(
  'OSAC_UI_BASE_URL must be an absolute http(s) URL with no embedded username/password.',
);
let parsedBaseURL: URL;
try {
  parsedBaseURL = new URL(baseURL);
} catch {
  throw invalidBaseURLError;
}
if (parsedBaseURL.protocol !== 'http:' && parsedBaseURL.protocol !== 'https:') {
  throw invalidBaseURLError;
}
if (parsedBaseURL.username || parsedBaseURL.password) {
  throw invalidBaseURLError;
}

const flowMode = process.env.OSAC_VM_FLOW_MODE ?? 'full';
if (flowMode !== 'create' && flowMode !== 'delete' && flowMode !== 'full') {
  throw new Error('OSAC_VM_FLOW_MODE must be create, delete, or full.');
}

const allFullFlowsProjectRequested = process.argv.some((argument) =>
  argument.includes('vmaas-all-full-flows'),
);
const fullHappyFlowProjectRequested = process.argv.some(
  (argument) => argument.includes('vmaas_full_happy_basic') || allFullFlowsProjectRequested,
);
const fullFlowProjectRequested = process.argv.some(
  (argument) =>
    argument.includes('vmaas-full-flow') ||
    fullHappyFlowProjectRequested ||
    argument.includes('vm-flow'),
);
const fullFlowDeletionRequested = flowMode === 'delete' && fullFlowProjectRequested;

const hasExplicitRunState =
  Boolean(process.env.OSAC_CATALOG_TEST_RUN_ID) &&
  Boolean(process.env.OSAC_DISK_IMAGE_TEST_RUN_ID) &&
  Boolean(process.env.OSAC_STORAGE_TIER_TEST_RUN_ID);
const persistedRunState =
  fullFlowDeletionRequested && !hasExplicitRunState ? readVmaasFullFlowRunState() : undefined;

// Share one unique ID across Playwright projects so deletion only targets this run's image.
const diskImageTestRunId =
  process.env.OSAC_DISK_IMAGE_TEST_RUN_ID ??
  persistedRunState?.diskImageTestRunId ??
  randomUUID().replace(/-/g, '').slice(0, 12);
if (!/^[a-z0-9]{1,32}$/i.test(diskImageTestRunId)) {
  throw new Error('OSAC_DISK_IMAGE_TEST_RUN_ID must contain 1-32 letters or digits.');
}
process.env.OSAC_DISK_IMAGE_TEST_RUN_ID = diskImageTestRunId.toLowerCase();

// Share a unique ID across Storage tier projects so teardown only targets this run's tier.
const storageTierTestRunId =
  process.env.OSAC_STORAGE_TIER_TEST_RUN_ID ??
  persistedRunState?.storageTierTestRunId ??
  randomUUID().replace(/-/g, '').slice(0, 12);
if (!/^[a-z0-9]{1,32}$/i.test(storageTierTestRunId)) {
  throw new Error('OSAC_STORAGE_TIER_TEST_RUN_ID must contain 1-32 letters or digits.');
}
process.env.OSAC_STORAGE_TIER_TEST_RUN_ID = storageTierTestRunId.toLowerCase();

// Share a unique ID across catalog projects so teardown only targets this run's item.
const catalogTestRunId =
  process.env.OSAC_CATALOG_TEST_RUN_ID ??
  persistedRunState?.catalogTestRunId ??
  randomUUID().replace(/-/g, '').slice(0, 12);
if (!/^[a-z0-9]{1,32}$/i.test(catalogTestRunId)) {
  throw new Error('OSAC_CATALOG_TEST_RUN_ID must contain 1-32 letters or digits.');
}
process.env.OSAC_CATALOG_TEST_RUN_ID = catalogTestRunId.toLowerCase();

// Storage E2E run identity: always generated, matching the per-run IDs the
// other flows use for resource ownership and cleanup.
const storageRunId = process.env.OSAC_STORAGE_E2E_RUN_ID ?? randomUUID().replace(/-/g, '');
if (!/^[a-f0-9]{32}$/.test(storageRunId)) {
  throw new Error('OSAC_STORAGE_E2E_RUN_ID must be 32 lowercase hexadecimal characters.');
}
process.env.OSAC_STORAGE_E2E_RUN_ID = storageRunId;
process.env.OSAC_STORAGE_E2E_RUN_TOKEN ??= randomUUID();
process.env.OSAC_STORAGE_E2E_RUN_DIR = path.join(
  process.env.OSAC_STORAGE_E2E_RUN_DIR_BASE ?? process.env.OSAC_E2E_CREDENTIALS_DIR ?? tmpdir(),
  `osac-storage-${storageRunId}`,
);
process.env.OSAC_STORAGE_E2E_CATALOG ??= `storage-e2e-catalog-${storageRunId}`;
process.env.OSAC_STORAGE_E2E_DISK_IMAGE ??= `storage-e2e-image-${storageRunId}`;
process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ??= `storage-e2e-type-${storageRunId}`;

if (flowMode !== 'delete' && fullFlowProjectRequested && !process.argv.includes('--list')) {
  writeVmaasFullFlowRunState({
    catalogTestRunId: catalogTestRunId.toLowerCase(),
    diskImageTestRunId: diskImageTestRunId.toLowerCase(),
    storageTierTestRunId: storageTierTestRunId.toLowerCase(),
  });
}

// Ad hoc specs (typically written by an AI agent to manually verify a change)
// live in this gitignored scratch directory, never under src/ — that keeps
// the "throwaway, not a test suite" boundary obvious to anyone browsing the
// package, instead of relying on everyone remembering src/*.spec.ts is ignored.
const scratchDir = path.join(path.dirname(fileURLToPath(import.meta.url)), 'scratch');
fs.mkdirSync(scratchDir, { recursive: true });
const e2eDir = path.join(path.dirname(fileURLToPath(import.meta.url)), '../e2e-tests/src');
const genericDir = path.join(e2eDir, 'generic');
const vmaasDir = path.join(e2eDir, 'vmaas');
const networkingDir = path.join(e2eDir, 'networking');
const secretsDir = path.join(e2eDir, 'secrets');
const preResourceBaseCreateTestMatch =
  /create\.(instance_type|disk_images|storage_tier|tenant)\.spec\.ts/;
const preResourceCatalogCreateTestMatch = /create\.catalog\.spec\.ts/;
const preResourceDeleteTestMatch =
  /delete\.(catalog|disk_images|instance_type|storage_tier)\.spec\.ts/;
const preResourceTestMatch =
  flowMode === 'delete' ? preResourceDeleteTestMatch : preResourceCatalogCreateTestMatch;
const diskImageTestMatch =
  flowMode === 'delete' ? /delete\.disk_images\.spec\.ts/ : /create\.disk_images\.spec\.ts/;
const instanceTypeTestMatch =
  flowMode === 'delete' ? /delete\.instance_type\.spec\.ts/ : /create\.instance_type\.spec\.ts/;
const storageTierTestMatch =
  flowMode === 'delete' ? /delete\.storage_tier\.spec\.ts/ : /create\.storage_tier\.spec\.ts/;
const tenantTestMatch =
  flowMode === 'delete' ? /delete\.tenant\.spec\.ts/ : /create\.tenant\.spec\.ts/;
const catalogTestMatch =
  flowMode === 'delete' ? /delete\.catalog\.spec\.ts/ : /create\.catalog\.spec\.ts/;

// Video recording is opt-in via PW_VIDEO=on (default off) — handy for debugging
// a flow by watching the recording afterwards. PW_SLOW_MO adds a per-action
// delay in ms (e.g. PW_SLOW_MO=500) so the recording plays at human speed
// instead of instant fills/clicks. Note: enabling video also records the setup
// project, which types the real Keycloak password — leave PW_VIDEO off unless
// you're deliberately debugging the login flow.
const video = process.env.PW_VIDEO === 'on' ? 'on' : 'off';
const slowMo = Number(process.env.PW_SLOW_MO) || 0;

export default defineConfig({
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  // These tests mutate shared live resources. Stop after the first failure so
  // duplicate-resource failures do not allow the rest of the flow to proceed.
  maxFailures: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: 'html',
  expect: {
    timeout: 15_000,
  },
  use: {
    baseURL,
    trace: 'on-first-retry',
    video,
    launchOptions: { slowMo },
    // Dev/lab cluster routes commonly present a self-signed or cluster-internal
    // CA cert that Chromium doesn't trust by default (the same reason manual
    // testing against these environments always needs curl -k). Opt-in only —
    // this flow submits a real Keycloak password, so TLS verification stays on
    // by default.
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  },
  projects: [
    {
      name: 'setup',
      testDir: './src',
      testMatch: /auth\.setup\.ts/,
      // Traces record fill() arguments — never trace the project that types the
      // real Keycloak password, even if a future CI run retries it.
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'smoke',
      testDir: './src',
      testMatch: /smoke\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], storageState: AUTH_FILE },
      dependencies: ['setup'],
    },
    {
      name: 'chromium',
      testDir: scratchDir,
      use: { ...devices['Desktop Chrome'], storageState: AUTH_FILE },
      dependencies: ['setup'],
    },
    {
      name: 'tenant',
      testDir: genericDir,
      testMatch: tenantTestMatch,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: flowMode === 'full' ? 'tenant-delete' : undefined,
    },
    {
      name: 'vmaas-full-flow-pre-resource-base',
      testDir: genericDir,
      testMatch: preResourceBaseCreateTestMatch,
      fullyParallel: false,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: flowMode === 'full' ? 'tenant-delete' : undefined,
    },
    {
      name: 'vmaas-full-flow-pre-resource',
      testDir: genericDir,
      testMatch: preResourceTestMatch,
      fullyParallel: false,
      // In delete mode, catalog items must be removed before their disk images.
      workers: flowMode === 'delete' ? 1 : undefined,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: flowMode === 'delete' ? ['vm-flow'] : ['vmaas-full-flow-pre-resource-base'],
      teardown:
        flowMode === 'full'
          ? 'vmaas-full-flow-pre-resource-delete'
          : flowMode === 'delete'
            ? 'tenant-delete'
            : undefined,
    },
    {
      name: 'vm-flow',
      testDir: vmaasDir,
      testMatch: flowMode === 'delete' ? /delete\.vm\.spec\.ts/ : /create\.vm\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: flowMode === 'delete' ? [] : ['vmaas-full-flow-pre-resource'],
      // Keep the fallback reachable when the happy-flow dependency is skipped
      // after VM creation fails. A successful happy-flow deletion makes this
      // idempotent teardown a no-op because the VM is already absent.
      teardown: flowMode === 'full' ? 'vm-flow-teardown' : undefined,
    },
    {
      name: 'vmaas-storage-prerequisites',
      testDir: vmaasDir,
      testMatch: /storage-prerequisites\.create\.spec\.ts/,
      workers: 1,
      // A failed setup can leave a journal or uncertain resources for teardown.
      retries: 0,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: allFullFlowsProjectRequested
        ? ['vmaas_full_happy_basic', 'vmaas-full-resize']
        : [],
      teardown: 'vmaas-storage-prerequisites-delete',
    },
    {
      name: 'vmaas-storage-prerequisites-delete',
      testDir: vmaasDir,
      testMatch: /storage-prerequisites\.delete\.spec\.ts/,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'vmaas-storage',
      testDir: vmaasDir,
      testMatch: /storage\.vm\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      retries: 0,
      use: { ...devices['Desktop Chrome'], actionTimeout: 30_000, trace: 'off', video: 'off' },
      dependencies: ['vmaas-storage-prerequisites'],
    },
    {
      name: 'vm-flow-teardown',
      testDir: vmaasDir,
      testMatch: /delete\.vm\.spec\.ts/,
      fullyParallel: false,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // VM Start/Stop/Restart test, selected by the create_vm_power and
      // full_vm_power flow tags. In full mode vm-flow's teardown deletes the
      // VM after it. Not in vmaas-all-full-flows: vmaas_full_happy_basic
      // would delete the same VM in parallel.
      name: 'vm-flow-power-actions',
      testDir: vmaasDir,
      testMatch: /lifecycle\.vm\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['vm-flow'],
    },
    {
      // Delete-during-provisioning test, selected by the
      // full_vm_delete_provisioning flow tag. The spec creates and deletes its
      // own VM, so it only needs the tenant and catalog resources.
      name: 'vm-flow-delete-provisioning',
      testDir: vmaasDir,
      testMatch: /delete-provisioning\.vm\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['vmaas-full-flow-pre-resource'],
      teardown: 'vm-flow-delete-provisioning-teardown',
    },
    {
      // Removes a VM the delete-during-provisioning flow leaves behind when it
      // fails or times out. Idempotent: a green run leaves nothing to delete,
      // and the shared resource teardown never removes compute instances.
      name: 'vm-flow-delete-provisioning-teardown',
      testDir: vmaasDir,
      testMatch: /delete-provisioning-teardown\.vm\.spec\.ts/,
      fullyParallel: false,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'vmaas_full_happy_basic',
      testDir: vmaasDir,
      testMatch: /delete\.vm\.spec\.ts/,
      fullyParallel: false,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: flowMode === 'full' ? ['vm-flow'] : [],
    },
    {
      name: 'vmaas-resize',
      testDir: vmaasDir,
      testMatch: /resize\/resize\.(?:vm|gpu)\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['vmaas-full-flow-pre-resource'],
    },
    {
      name: 'vmaas-full-resize',
      testDir: vmaasDir,
      testMatch: /$^/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['vmaas-resize'],
    },
    {
      name: 'vmaas-all-full-flows',
      testDir: vmaasDir,
      testMatch: /$^/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      // Add future complete VMaaS flows here as they become available.
      dependencies: ['vmaas_full_happy_basic', 'vmaas-full-resize', 'vmaas-storage'],
    },
    {
      // VM creation validation (VM-10): invalid names, duplicate, missing fields, quota.
      // Opt-in negative suite — not in vmaas-all-full-flows, depends on generic
      // catalog+instanceType+diskImage prerequisites (vmaas-full-flow-pre-resource).
      name: 'vmaas-vm-create-validation',
      testDir: vmaasDir,
      testMatch: /vm-create-validation\.spec\.ts/,
      workers: 1,
      fullyParallel: false,
      retries: 0,
      use: { ...devices['Desktop Chrome'], actionTimeout: 30_000, trace: 'off', video: 'off' },
      dependencies: ['vmaas-full-flow-pre-resource'],
    },
    {
      name: 'vmaas-full-flow-pre-resource-delete',
      testDir: genericDir,
      testMatch: preResourceDeleteTestMatch,
      fullyParallel: false,
      // Playwright schedules separate files concurrently unless workers is set.
      // Delete the catalog item first so it no longer references the disk image.
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'storage-tier',
      testDir: genericDir,
      testMatch: storageTierTestMatch,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: flowMode === 'full' ? 'storage-tier-delete' : undefined,
    },
    {
      name: 'storage-tier-delete',
      testDir: genericDir,
      testMatch: /delete\.storage_tier\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'instance-type',
      testDir: genericDir,
      testMatch: instanceTypeTestMatch,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: flowMode === 'full' ? 'instance-type-delete' : undefined,
    },
    {
      name: 'instance-type-lifecycle',
      testDir: genericDir,
      testMatch: /lifecycle\.instance_type\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['instance-type'],
    },
    {
      name: 'instance-type-delete',
      testDir: genericDir,
      testMatch: /delete\.instance_type\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'tenant-delete',
      testDir: genericDir,
      testMatch: /delete\.tenant\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'disk-image',
      testDir: genericDir,
      testMatch: diskImageTestMatch,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: flowMode === 'full' ? 'disk-image-delete' : undefined,
    },
    {
      name: 'disk-image-lifecycle',
      testDir: genericDir,
      testMatch: /lifecycle\.disk_images\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['disk-image'],
    },
    {
      name: 'disk-image-delete',
      testDir: genericDir,
      testMatch: /delete\.disk_images\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      name: 'catalog',
      testDir: genericDir,
      testMatch: catalogTestMatch,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: flowMode === 'delete' ? [] : ['disk-image', 'instance-type'],
      teardown: flowMode === 'full' ? 'catalog-delete' : undefined,
    },
    {
      name: 'catalog-delete',
      testDir: genericDir,
      testMatch: /delete\.catalog\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // Networking suite. The pool project provisions the External IP pool the
      // tenant flows allocate from. It deliberately has no teardown: a
      // dependency's teardown would run before the dependent project uses the
      // pool. `external-ip-delete` removes the External IP and, when the suite
      // provisioned it, the pool.
      name: 'external-ip-pool',
      testDir: networkingDir,
      testMatch: /create\.external_ip_pool\.spec\.ts/,
      fullyParallel: false,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // One worker keeps files in order: create, then isolation and list
      // against the created resource, then the teardown. fullyParallel alone
      // only serializes tests inside a file, not files against each other.
      name: 'external-ip',
      testDir: networkingDir,
      testMatch: /(?:create|isolation|list)\.external_ip\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      dependencies: ['external-ip-pool'],
      teardown: 'external-ip-delete',
    },
    {
      name: 'external-ip-delete',
      testDir: networkingDir,
      testMatch: /delete\.external_ip\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // One worker keeps the create and edit files in order and avoids two
      // runs competing for the same READY virtual network.
      name: 'security-group',
      testDir: networkingDir,
      testMatch: /(?:create|edit)\.security_group\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: 'security-group-delete',
    },
    {
      name: 'security-group-delete',
      testDir: networkingDir,
      testMatch: /delete\.security_group\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // Subnet flows. One worker keeps files in order: create (which records the
      // subnet and the network it used), then the list checks, then the teardown.
      name: 'subnet',
      testDir: networkingDir,
      testMatch: /(?:create|list)\.subnet\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: 'subnet-delete',
    },
    {
      name: 'subnet-delete',
      testDir: networkingDir,
      testMatch: /delete\.subnet\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
    {
      // Secret flows. One worker keeps the journey and its teardown in order; the
      // teardown deletes only the ids the journey recorded. Tracing and video stay
      // off so secret data never reaches artifacts.
      name: 'secret',
      testDir: secretsDir,
      testMatch: /windows_user_data\.lifecycle\.spec\.ts/,
      fullyParallel: false,
      workers: 1,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
      teardown: 'secret-delete',
    },
    {
      name: 'secret-delete',
      testDir: secretsDir,
      testMatch: /delete\.secret\.spec\.ts/,
      use: { ...devices['Desktop Chrome'], trace: 'off', video: 'off' },
    },
  ],
});
