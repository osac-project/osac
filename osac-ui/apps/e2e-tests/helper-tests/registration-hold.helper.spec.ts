/**
 * Hermetic regression tests for the registration-hold harness
 * (src/vmaas/storage/registration_hold.ts), driven through the shell mock in
 * mock-registration-hold.sh instead of a cluster. No test below contacts
 * Kubernetes or types credentials.
 *
 * Env-var contract: test.beforeEach deletes every OSAC_REGISTRATION_HOLD_*,
 * OSAC_MOCK_HOLD_*, OSAC_STORAGE_E2E_RUN_DIR and KUBECONFIG variable so each
 * test starts from a clean configuration, and test.afterEach restores the
 * values this worker inherited (deleting keys that were originally unset).
 * Individual tests set:
 * - the OSAC_REGISTRATION_HOLD_* variables: the harness configuration under
 *   test, exactly as the runner and container would export them;
 * - OSAC_MOCK_HOLD_LOG: file collecting one JSON argv line per mock call;
 * - OSAC_MOCK_HOLD_STATE: directory holding the mock's retry counters;
 * - OSAC_MOCK_HOLD_FAIL_ACTION (one action, or several as a comma-separated
 *   list), OSAC_MOCK_HOLD_READY_AFTER, OSAC_MOCK_HOLD_BIND_AFTER and
 *   OSAC_MOCK_HOLD_CLEANUP_AFTER: the mocked failure and retry behavior;
 * - KUBECONFIG: only to exercise the harness's kubeconfig fallback.
 */

import { expect, test } from '@playwright/test';
import { chmod, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { basename, dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  type HoldTarget,
  RegistrationHold,
  RegistrationHoldArmUnresolved,
  type RegistrationHoldSettings,
  getRegistrationHoldSettings,
} from '../src/vmaas/storage/registration_hold';

const mockPath = fileURLToPath(new URL('./mock-registration-hold.sh', import.meta.url));

const target: HoldTarget = {
  runId: 'hold-helper-test',
  tenant: 'test-tenant',
  project: 'test-project',
  vmName: 'test-vm',
};

const managedEnvKeys = [
  'KUBECONFIG',
  'OSAC_STORAGE_E2E_RUN_DIR',
  'OSAC_REGISTRATION_HOLD_BIN',
  'OSAC_REGISTRATION_HOLD_KUBECONFIG',
  'OSAC_REGISTRATION_HOLD_CONTEXT',
  'OSAC_REGISTRATION_HOLD_NAMESPACE',
  'OSAC_REGISTRATION_HOLD_DEPLOYMENT',
  'OSAC_REGISTRATION_HOLD_CONTAINER',
  'OSAC_REGISTRATION_HOLD_SERVICE_ACCOUNT',
  'OSAC_REGISTRATION_HOLD_JOURNAL_DIR',
  'OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES',
  'OSAC_MOCK_HOLD_LOG',
  'OSAC_MOCK_HOLD_STATE',
  'OSAC_MOCK_HOLD_FAIL_ACTION',
  'OSAC_MOCK_HOLD_READY_AFTER',
  'OSAC_MOCK_HOLD_BIND_AFTER',
  'OSAC_MOCK_HOLD_CLEANUP_AFTER',
] as const;

let inheritedEnv: Record<string, string | undefined>;

test.beforeEach(() => {
  inheritedEnv = Object.fromEntries(managedEnvKeys.map((key) => [key, process.env[key]]));
  // Start from a clean fixture and mock configuration: leftover variables
  // from an earlier test would silently change which behavior is exercised.
  for (const key of managedEnvKeys) {
    delete process.env[key];
  }
});

test.afterEach(() => {
  // Restore the inherited environment exactly, including keys that were
  // originally unset, so this spec cannot leak its configuration sideways
  // into other helper specs sharing the worker.
  for (const [key, value] of Object.entries(inheritedEnv)) {
    if (value === undefined) {
      delete process.env[key];
    } else {
      process.env[key] = value;
    }
  }
});

const buildSettings = (journalDir: string): RegistrationHoldSettings => ({
  // The marker values double as leak detectors: every error message must
  // stay free of them because they all originate from the environment.
  binary: mockPath,
  kubeconfig: 'KUBECONFIG-PATH-MUST-NOT-LEAK',
  context: 'CONTEXT-MUST-NOT-LEAK',
  namespace: 'NAMESPACE-MUST-NOT-LEAK',
  deployment: 'DEPLOYMENT-MUST-NOT-LEAK',
  container: 'CONTAINER-MUST-NOT-LEAK',
  serviceAccount: 'SERVICE-ACCOUNT-MUST-NOT-LEAK',
  journalDir,
  lifetimeMinutes: 3,
});

const prepareMockRun = async (): Promise<{ directory: string; logFile: string }> => {
  // A fresh directory per test keeps the argv log and the mock counters from
  // leaking between tests; the harness also creates its journal directory
  // inside it, so one recursive removal cleans everything up.
  const directory = await mkdtemp(join(tmpdir(), 'osac-registration-hold-test-'));
  const logFile = join(directory, 'argv.jsonl');
  process.env.OSAC_MOCK_HOLD_LOG = logFile;
  process.env.OSAC_MOCK_HOLD_STATE = directory;
  return { directory, logFile };
};

const readArgv = async (logFile: string): Promise<string[][]> =>
  (await readFile(logFile, 'utf8'))
    .split('\n')
    .filter(Boolean)
    .map((line) => JSON.parse(line) as string[]);

const actionOf = (argv: readonly string[]): string => {
  const actionFlag = argv.find((argument) => argument.startsWith('--action='));
  return actionFlag === undefined ? '' : actionFlag.slice('--action='.length);
};

const expectedInstallArgv = (hold: RegistrationHold): string[] => [
  '--action=install',
  '--kubeconfig=KUBECONFIG-PATH-MUST-NOT-LEAK',
  '--context=CONTEXT-MUST-NOT-LEAK',
  '--namespace=NAMESPACE-MUST-NOT-LEAK',
  '--deployment=DEPLOYMENT-MUST-NOT-LEAK',
  '--container=CONTAINER-MUST-NOT-LEAK',
  '--service-account=SERVICE-ACCOUNT-MUST-NOT-LEAK',
  `--journal=${hold.journalPath}`,
  '--timeout=30s',
  '--run-id=hold-helper-test',
  '--tenant=test-tenant',
  '--project=test-project',
  '--vm-name=test-vm',
  '--lifetime=3m',
];

test('leaves the flow unconfigured when the fixture binary is not set', () => {
  // Without the opt-in binary the whole journey must report Not run rather
  // than fail, so umbrella runs stay green on deployments without it.
  expect(getRegistrationHoldSettings()).toBeUndefined();
});

test('applies the documented defaults for the fixture target', () => {
  process.env.OSAC_REGISTRATION_HOLD_BIN = mockPath;
  process.env.OSAC_REGISTRATION_HOLD_KUBECONFIG = 'KUBECONFIG-PATH-MUST-NOT-LEAK';
  process.env.OSAC_REGISTRATION_HOLD_CONTEXT = 'test-context';
  expect(getRegistrationHoldSettings()).toEqual({
    binary: mockPath,
    kubeconfig: 'KUBECONFIG-PATH-MUST-NOT-LEAK',
    context: 'test-context',
    // The identities below must match the installer's rendered controller
    // Deployment, so a default deployment needs no overrides at all.
    namespace: 'osac',
    deployment: 'fulfillment-controller',
    container: 'controller',
    serviceAccount: 'default',
    journalDir: tmpdir(),
    lifetimeMinutes: 8,
  });
});

test('falls back to KUBECONFIG for the fixture kubeconfig', () => {
  process.env.OSAC_REGISTRATION_HOLD_BIN = mockPath;
  process.env.KUBECONFIG = 'KUBECONFIG-PATH-MUST-NOT-LEAK';
  process.env.OSAC_REGISTRATION_HOLD_CONTEXT = 'test-context';
  expect(getRegistrationHoldSettings()?.kubeconfig).toBe('KUBECONFIG-PATH-MUST-NOT-LEAK');
});

test('refuses to configure the fixture without a kubeconfig', () => {
  process.env.OSAC_REGISTRATION_HOLD_BIN = mockPath;
  process.env.OSAC_REGISTRATION_HOLD_CONTEXT = 'test-context';
  expect(() => getRegistrationHoldSettings()).toThrow('requires a kubeconfig');
});

test('refuses to configure the fixture without an explicit context', () => {
  process.env.OSAC_REGISTRATION_HOLD_BIN = mockPath;
  process.env.OSAC_REGISTRATION_HOLD_KUBECONFIG = 'KUBECONFIG-PATH-MUST-NOT-LEAK';
  expect(() => getRegistrationHoldSettings()).toThrow('requires an explicit context');
});

test('rejects a fixture binary that is not an executable regular file', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'osac-registration-hold-test-'));
  try {
    process.env.OSAC_REGISTRATION_HOLD_KUBECONFIG = 'KUBECONFIG-PATH-MUST-NOT-LEAK';
    process.env.OSAC_REGISTRATION_HOLD_CONTEXT = 'test-context';
    // A regular file without execute permission must be refused before any
    // command runs, as must a directory or a missing path.
    const plain = join(directory, 'not-executable');
    await writeFile(plain, '#!/usr/bin/env bash\nexit 0\n');
    await chmod(plain, 0o644);
    process.env.OSAC_REGISTRATION_HOLD_BIN = plain;
    expect(() => getRegistrationHoldSettings()).toThrow(
      'OSAC_REGISTRATION_HOLD_BIN is not an executable regular file.',
    );
    process.env.OSAC_REGISTRATION_HOLD_BIN = directory;
    expect(() => getRegistrationHoldSettings()).toThrow(
      'OSAC_REGISTRATION_HOLD_BIN is not an executable regular file.',
    );
    process.env.OSAC_REGISTRATION_HOLD_BIN = join(directory, 'missing');
    expect(() => getRegistrationHoldSettings()).toThrow(
      'OSAC_REGISTRATION_HOLD_BIN is not an executable regular file.',
    );
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('validates the requested lease lifetime', () => {
  process.env.OSAC_REGISTRATION_HOLD_BIN = mockPath;
  process.env.OSAC_REGISTRATION_HOLD_KUBECONFIG = 'KUBECONFIG-PATH-MUST-NOT-LEAK';
  process.env.OSAC_REGISTRATION_HOLD_CONTEXT = 'test-context';
  // Anything outside 6..10 minutes, and any non-integer spelling, must be
  // refused: the admission check needs 240 s of lease remaining and the
  // pending-observation window 300 s, so a lease of five minutes or less
  // cannot complete even with an instant create and bind, and the fixture
  // caps the lease at ten minutes.
  for (const invalid of ['2', '5', '11', '0', 'abc', '2.5', '-4', '8m', ' ']) {
    process.env.OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES = invalid;
    expect(() => getRegistrationHoldSettings(), `lifetime: '${invalid}'`).toThrow(
      'must be an integer between 6 and 10',
    );
  }
  process.env.OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES = '7';
  expect(getRegistrationHoldSettings()?.lifetimeMinutes).toBe(7);
  delete process.env.OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES;
  expect(getRegistrationHoldSettings()?.lifetimeMinutes).toBe(8);
  process.env.OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES = '';
  expect(getRegistrationHoldSettings()?.lifetimeMinutes).toBe(8);
});

test('arms with only the explicit install flags and retries ready until it succeeds', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_READY_AFTER = '3';
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 30_000,
      intervalMs: 10,
    });
    const argv = await readArgv(logFile);
    // Install runs exactly once with only explicitly configured values and
    // the exact reservation target: the fixture has no ambient fallbacks, so
    // a missing or extra flag would silently change which cluster or
    // controller is touched.
    expect(argv).toHaveLength(4);
    expect(argv[0]).toEqual(expectedInstallArgv(hold));
    // ready stays a single bounded check per call; the two scripted failures
    // prove the harness retried instead of accepting a not-ready rollout.
    expect(argv.slice(1).map(actionOf)).toEqual(['ready', 'ready', 'ready']);
    expect(hold.remainingMs()).toBeGreaterThan(0);
    await hold.cleanup({ vmAndVolumesAbsent: true });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('forwards an empty project as an explicit empty flag', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    await RegistrationHold.arm(
      buildSettings(directory),
      { ...target, project: '' },
      { readyDeadlineMs: 10_000, intervalMs: 10 },
    );
    // An empty project is a valid exact selection value and must reach the
    // fixture as an explicit empty flag, not be dropped or defaulted.
    expect((await readArgv(logFile))[0]).toContain('--project=');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('refuses an invalid reservation target before anything is created', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    // Label-unsafe run IDs and empty tenant or VM names must fail before the
    // journal directory or any fixture object exists.
    await expect(
      RegistrationHold.arm(
        buildSettings(directory),
        { ...target, runId: 'Invalid_Run' },
        { readyDeadlineMs: 10_000, intervalMs: 10 },
      ),
    ).rejects.toThrow('run ID must be label-safe');
    await expect(
      RegistrationHold.arm(
        buildSettings(directory),
        { ...target, tenant: '' },
        { readyDeadlineMs: 10_000, intervalMs: 10 },
      ),
    ).rejects.toThrow('exact public tenant name');
    await expect(
      RegistrationHold.arm(
        buildSettings(directory),
        { ...target, vmName: '' },
        { readyDeadlineMs: 10_000, intervalMs: 10 },
      ),
    ).rejects.toThrow('run-owned VM name');
    // No CLI call may have happened for any of the refused targets.
    await expect(readArgv(logFile)).rejects.toThrow();
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('never reports an armed hold while ready keeps failing', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'ready';
    // A short deadline keeps the test fast; the harness must still perform
    // more than one bounded check before giving up.
    await expect(
      RegistrationHold.arm(buildSettings(directory), target, {
        readyDeadlineMs: 1_000,
        intervalMs: 25,
      }),
    ).rejects.toThrow("fixture 'ready'");
    const argv = (await readArgv(logFile)).map(actionOf);
    expect(argv.filter((action) => action === 'ready').length).toBeGreaterThan(1);
    // The failed arm must have rolled the reservation back through the same
    // journal: release first, then cleanup.
    expect(argv.slice(-2)).toEqual(['release', 'cleanup']);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('rolls back through release and cleanup when install itself fails', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'install';
    const failure = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    }).then(
      () => {
        throw new Error('arm unexpectedly succeeded');
      },
      (error: unknown) => error,
    );
    // The rollback completed, so the caller sees the original install
    // failure — not an unresolved-rollback error that would retain the
    // tenant for an operator.
    expect(failure).toBeInstanceOf(Error);
    expect(failure).not.toBeInstanceOf(RegistrationHoldArmUnresolved);
    expect((failure as Error).message).toContain("fixture 'install'");
    // Install checkpoints its objects, so the rollback is release followed by
    // cleanup through the journal even though install never succeeded.
    expect((await readArgv(logFile)).map(actionOf)).toEqual(['install', 'release', 'cleanup']);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('reports an unresolved rollback when release also fails', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    // Both install and its rollback's release fail: the fixture objects may
    // still exist and only the journal names them, so arm must surface an
    // error the caller can use to retain every resource.
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'install,release';
    const failure = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    }).then(
      () => {
        throw new Error('arm unexpectedly succeeded');
      },
      (error: unknown) => error,
    );
    expect(failure).toBeInstanceOf(RegistrationHoldArmUnresolved);
    const unresolved = failure as RegistrationHoldArmUnresolved;
    // The message carries both the original failure and the rollback
    // failure, sanitized, and points at the journal for recovery.
    expect(unresolved.message).toContain("fixture 'install'");
    expect(unresolved.message).toContain("fixture 'release'");
    expect(unresolved.rollbackFailure).toBeInstanceOf(Error);
    // The journal path points inside the fresh private directory, so an
    // operator can find exactly the reservation that may still be armed.
    expect(unresolved.journalPath.startsWith(directory)).toBe(true);
    expect(basename(unresolved.journalPath)).toBe('registration-hold.json');
    // The rollback never reached cleanup, so nothing else was touched.
    expect((await readArgv(logFile)).map(actionOf)).toEqual(['install', 'release']);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('retries cleanup until the unconfigured rollout is observed', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_CLEANUP_AFTER = '3';
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await hold.cleanup({ vmAndVolumesAbsent: true }, { deadlineMs: 30_000, intervalMs: 10 });
    // Cleanup verifies the unconfigured controller rollout in a single
    // attempt; the harness must retry it with a bounded deadline, and the
    // release before it stays a single call because it already succeeded.
    expect((await readArgv(logFile)).map(actionOf)).toEqual([
      'install',
      'ready',
      'release',
      'cleanup',
      'cleanup',
      'cleanup',
    ]);
    const settled = (await readArgv(logFile)).length;
    // A second cleanup is a no-op once the fixture objects are gone.
    await hold.cleanup({ vmAndVolumesAbsent: true });
    expect(await readArgv(logFile)).toHaveLength(settled);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('gives up cleanup after the deadline and names the action', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'cleanup';
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await expect(
      hold.cleanup({ vmAndVolumesAbsent: true }, { deadlineMs: 100, intervalMs: 10 }),
    ).rejects.toThrow("fixture 'cleanup'");
    // The bounded retry gave up at the deadline and named the action. The
    // call count is deliberately not pinned here: subprocess startup can
    // consume the whole 100 ms budget, so a single attempt is a valid
    // outcome of the same deadline; deterministic retry-count coverage
    // lives in the bind test, which scripts the failures it retries.
    const cleanupCalls = (await readArgv(logFile)).filter((call) => actionOf(call) === 'cleanup');
    expect(cleanupCalls.length).toBeGreaterThanOrEqual(1);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('retries bind until the controller binding is observed', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_BIND_AFTER = '3';
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await hold.bind('vm-returned-id', { deadlineMs: 30_000, intervalMs: 10 });
    const bindCalls = (await readArgv(logFile)).filter((call) => actionOf(call) === 'bind');
    // Each bind call verifies once; the first two scripted failures prove the
    // harness retried, and every attempt must carry the returned VM ID.
    expect(bindCalls).toHaveLength(3);
    for (const call of bindCalls) {
      expect(call).toContain('--vm-id=vm-returned-id');
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('gives up bind after the deadline and names the action', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'bind';
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await expect(hold.bind('vm-returned-id', { deadlineMs: 400, intervalMs: 25 })).rejects.toThrow(
      "fixture 'bind'",
    );
    // A failed bind is a spec-level failure: it must not roll back the hold,
    // because the fixture is still armed and the caller decides what to do.
    const argv = (await readArgv(logFile)).map(actionOf);
    expect(argv[argv.length - 1]).toBe('bind');
    expect(argv).not.toContain('release');
    expect(argv).not.toContain('cleanup');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('keeps release idempotent and callable after cleanup', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await hold.release();
    await hold.release();
    // A repeated release must be a silent no-op, not a second CLI call.
    expect((await readArgv(logFile)).filter((call) => actionOf(call) === 'release')).toHaveLength(
      1,
    );
    await hold.cleanup({ vmAndVolumesAbsent: true });
    const settled = (await readArgv(logFile)).length;
    // After cleanup the fixture objects are gone: a release from a finally
    // block must neither fail the run nor resurrect anything.
    await hold.release();
    expect(await readArgv(logFile)).toHaveLength(settled);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('refuses cleanup without the verified-absence guard and issues no CLI call', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    const before = (await readArgv(logFile)).length;
    // The guard is the speed bump that orders fixture removal after VM
    // ownership cleanup: wrong or missing values must throw before any CLI
    // call can touch the cluster.
    await expect(
      hold.cleanup({ vmAndVolumesAbsent: false } as unknown as { vmAndVolumesAbsent: true }),
    ).rejects.toThrow('vmAndVolumesAbsent');
    await expect(
      hold.cleanup(undefined as unknown as { vmAndVolumesAbsent: true }),
    ).rejects.toThrow('vmAndVolumesAbsent');
    expect(await readArgv(logFile)).toHaveLength(before);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('runs cleanup as release then cleanup exactly once', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    await hold.cleanup({ vmAndVolumesAbsent: true });
    // Release must precede the CLI cleanup so a held VM can never resume
    // registration after the fixture objects are removed.
    expect((await readArgv(logFile)).map(actionOf)).toEqual([
      'install',
      'ready',
      'release',
      'cleanup',
    ]);
    const settled = (await readArgv(logFile)).length;
    // A second cleanup is a no-op: the run-owned teardown stays safe in a
    // finally block that already ran.
    await hold.cleanup({ vmAndVolumesAbsent: true });
    expect(await readArgv(logFile)).toHaveLength(settled);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('creates a private per-run journal directory', async () => {
  const { directory } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    // The journal directory is created fresh per run inside the configured
    // parent and must be private: the fixture refuses a shared directory and
    // the journal itself records cluster-identifying material.
    const journalDirectory = dirname(hold.journalPath);
    expect(journalDirectory.startsWith(directory)).toBe(true);
    expect((await stat(journalDirectory)).mode & 0o777).toBe(0o700);
    expect(basename(hold.journalPath)).toBe('registration-hold.json');
    await hold.cleanup({ vmAndVolumesAbsent: true });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('keeps fixture failure messages free of environment values', async () => {
  const { directory, logFile } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    process.env.OSAC_MOCK_HOLD_FAIL_ACTION = 'release';
    // A failing action surfaces the action name and the fixture's sanitized
    // stderr, never the kubeconfig path or the other environment values.
    const failure = await hold.release().then(
      () => {
        throw new Error('release unexpectedly succeeded');
      },
      (error: Error) => error,
    );
    expect(failure.message).toContain("fixture 'release'");
    expect(failure.message).toContain('simulated fixture failure');
    for (const marker of [
      'KUBECONFIG-PATH-MUST-NOT-LEAK',
      'CONTEXT-MUST-NOT-LEAK',
      'NAMESPACE-MUST-NOT-LEAK',
      'DEPLOYMENT-MUST-NOT-LEAK',
    ]) {
      expect(failure.message).not.toContain(marker);
    }
    // A failed release stays unrecorded, so cleanup retries it before
    // removing the fixture objects.
    delete process.env.OSAC_MOCK_HOLD_FAIL_ACTION;
    await hold.cleanup({ vmAndVolumesAbsent: true });
    expect((await readArgv(logFile)).map(actionOf)).toEqual([
      'install',
      'ready',
      'release',
      'release',
      'cleanup',
    ]);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('keeps spawn failures free of the binary path', async () => {
  const { directory } = await prepareMockRun();
  try {
    // A missing binary exercises the spawn-failure path: Node's raw error
    // embeds the whole argv, so the harness must classify it without ever
    // quoting the path or the command line.
    const settings = { ...buildSettings(directory), binary: 'BINARY-PATH-MUST-NOT-LEAK' };
    const failure = await RegistrationHold.arm(settings, target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    }).then(
      () => {
        throw new Error('arm unexpectedly succeeded');
      },
      (error: Error) => error,
    );
    expect(failure.message).toContain("'install'");
    expect(failure.message).toContain('could not be found');
    expect(failure.message).not.toContain('BINARY-PATH-MUST-NOT-LEAK');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('reports a decreasing, never negative lease remainder', async () => {
  const { directory } = await prepareMockRun();
  try {
    const hold = await RegistrationHold.arm(buildSettings(directory), target, {
      readyDeadlineMs: 10_000,
      intervalMs: 10,
    });
    // The remainder starts within the requested three-minute lease and
    // shrinks as real time passes.
    const before = hold.remainingMs();
    expect(before).toBeLessThanOrEqual(3 * 60_000);
    await new Promise((resolve) => {
      setTimeout(resolve, 25);
    });
    const after = hold.remainingMs();
    expect(after).toBeLessThan(before);
    // Past expiry the remainder must clamp at zero instead of reporting
    // negative time; production code computes this from real time, so the
    // test pokes the readonly field to simulate an expired lease.
    (hold as unknown as { expiresAt: Date }).expiresAt = new Date(Date.now() - 60_000);
    expect(hold.remainingMs()).toBe(0);
    await hold.cleanup({ vmAndVolumesAbsent: true });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
