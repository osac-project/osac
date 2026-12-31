/**
 * Harness for the disposable registration-pause fixture
 * (fulfillment-service/it/fixtures/registration-pause).
 *
 * The fixture is a Go CLI that pauses initial Volume registration for one
 * run-owned VM: `install` restarts the fulfillment controller with one extra
 * startup argument, `ready` is a single bounded readiness check, `bind`
 * verifies the controller's binding of the returned VM ID, and
 * `release`/`cleanup` undo the hold through a private journal. This module
 * drives that CLI for the VMaaS storage registration-hold spec
 * (storage.registration-hold.spec.ts): the spec wraps every call in
 * testStep, while this module stays a plain helper with no Playwright
 * reporter dependencies of its own.
 *
 * The flow is opt-in. `getRegistrationHoldSettings` reads the environment on
 * every call (resolved per call so helper tests can repoint the values after
 * module load):
 *
 * - OSAC_REGISTRATION_HOLD_BIN: absolute path to the built fixture binary.
 *   Unset disables the flow (the spec reports Not run); set, it must be an
 *   executable regular file.
 * - OSAC_REGISTRATION_HOLD_KUBECONFIG: kubeconfig for the fixture, falling
 *   back to KUBECONFIG; one of the two is required. It must be able to patch
 *   the controller Deployment and create the fixture's ConfigMap, Role and
 *   RoleBinding in the controller namespace. It is a credential: this module
 *   never prints it, its path, or its contents.
 * - OSAC_REGISTRATION_HOLD_CONTEXT: explicit context inside that kubeconfig.
 *   Required with no default: the fixture refuses ambient context selection.
 * - OSAC_REGISTRATION_HOLD_NAMESPACE: controller namespace (default `osac`,
 *   the installer's default OSAC release namespace).
 * - OSAC_REGISTRATION_HOLD_DEPLOYMENT: controller Deployment (default
 *   `fulfillment-controller`, as rendered by
 *   fulfillment-service/charts/service/templates/controller/deployment.yaml).
 * - OSAC_REGISTRATION_HOLD_CONTAINER: controller container (default
 *   `controller`, the only container of that Deployment).
 * - OSAC_REGISTRATION_HOLD_SERVICE_ACCOUNT: controller ServiceAccount
 *   (default `default`; the Deployment pod spec sets no serviceAccountName).
 * - OSAC_REGISTRATION_HOLD_JOURNAL_DIR: parent directory for the per-run
 *   private journal directory (default OSAC_STORAGE_E2E_RUN_DIR, else the
 *   system temporary directory). Every arm() creates a fresh 0o700
 *   subdirectory in it; the fixture then creates the journal file
 *   `registration-hold.json` inside with mode 0o600.
 * - OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES: lease lifetime in minutes as an
 *   integer between 6 and 10 (default 8; this journey needs 240 s of lease
 *   remaining at admission and 300 s at the pending observation, and the
 *   fixture caps the lifetime at 10 minutes).
 *
 * Bounded retries: `ready` is retried for up to three minutes because a full
 * controller rollout takes up to two and the fixture reports a not-ready
 * rollout as a plain failure; `cleanup` is retried for the same reason — the
 * fixture verifies the unconfigured rollout in a single 30 s attempt and its
 * contract requires the harness to retry with a bounded deadline. `bind` is
 * retried for one minute. Test hooks can shorten every cadence.
 *
 * Failure messages name the failed action and carry only the fixture's own
 * sanitized stderr (trimmed and capped); they never contain environment
 * values, the kubeconfig path, or its contents, because Node's execFile
 * error message embeds the whole command line. One exception: an arm whose
 * rollback did not complete names the journal file, because an operator
 * needs exactly that path to recover.
 */

import { execFile } from 'node:child_process';
import { statSync } from 'node:fs';
import { mkdtemp, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { promisify } from 'node:util';

const execFileAsync = promisify(execFile);

/** The fixture CLI actions this module drives, one execFile call each. */
type FixtureAction = 'install' | 'ready' | 'bind' | 'release' | 'cleanup';

/** Per-operation deadline passed explicitly to the fixture CLI. */
const FIXTURE_OPERATION_TIMEOUT_MS = 30_000;

/**
 * execFile kill timeout, slightly above the fixture's own operation deadline
 * so the fixture's sanitized error is reported instead of a bare kill.
 */
const EXEC_TIMEOUT_MS = 40_000;

/** The fixture's stderr is sanitized by contract but capped against floods. */
const STDERR_LIMIT = 500;

const DEFAULT_LIFETIME_MINUTES = 8;
// This journey's own lease arithmetic sets the floor, tighter than the
// fixture CLI's 3..10 contract: admission must still see 240 s of lease
// remaining and the pending-observation window 300 s, so a lease of five
// minutes or less cannot complete even with an instant create and bind —
// arming one would restart the controller for an unavoidable failure.
const MINIMUM_LIFETIME_MINUTES = 6;
const MAXIMUM_LIFETIME_MINUTES = 10;
// A full controller rollout takes up to two minutes, and every ready call
// observes at most its own 30 s operation window. Three minutes lets the
// last in-flight attempt observe a rollout that completes at the two-minute
// mark with a full check window to spare.
const DEFAULT_READY_DEADLINE_MS = 180_000;
const DEFAULT_READY_INTERVAL_MS = 3_000;
const DEFAULT_BIND_DEADLINE_MS = 60_000;
const DEFAULT_BIND_INTERVAL_MS = 2_000;
// Cleanup verifies the unconfigured controller rollout — another full
// rollout — in one 30 s attempt, and the fixture contract requires the
// harness to retry it with a bounded deadline.
const DEFAULT_CLEANUP_DEADLINE_MS = 180_000;
const DEFAULT_CLEANUP_INTERVAL_MS = 3_000;

export interface RegistrationHoldSettings {
  binary: string;
  kubeconfig: string;
  context: string;
  namespace: string;
  deployment: string;
  container: string;
  serviceAccount: string;
  journalDir: string;
  lifetimeMinutes: number;
}

export interface HoldTarget {
  runId: string;
  tenant: string;
  project: string;
  vmName: string;
}

/**
 * Returns undefined when OSAC_REGISTRATION_HOLD_BIN is unset (the flow is
 * then reported Not run by the spec). Throws a clear Error when the BIN is
 * set but a required value is missing or the binary is not an executable
 * regular file.
 */
export const getRegistrationHoldSettings = (): RegistrationHoldSettings | undefined => {
  const binary = process.env.OSAC_REGISTRATION_HOLD_BIN ?? '';
  // Opt-in switch: without the fixture binary the whole journey is reported
  // as not run, so umbrella runs stay green on deployments without it.
  if (!binary) {
    return undefined;
  }
  // An explicit kubeconfig always wins; an empty value falls through like an
  // unset one so a stray empty variable cannot disable the fixture target.
  const kubeconfig = process.env.OSAC_REGISTRATION_HOLD_KUBECONFIG || process.env.KUBECONFIG || '';
  if (!kubeconfig) {
    throw new Error(
      'The registration-hold fixture requires a kubeconfig: set OSAC_REGISTRATION_HOLD_KUBECONFIG or KUBECONFIG.',
    );
  }
  const context = process.env.OSAC_REGISTRATION_HOLD_CONTEXT ?? '';
  if (!context) {
    throw new Error(
      'The registration-hold fixture requires an explicit context: set OSAC_REGISTRATION_HOLD_CONTEXT.',
    );
  }
  // Validate the binary before anything runs: statSync follows symlinks, so
  // what is checked is what execFile later executes. Failures are reported
  // without the path itself, which is an environment value.
  let binaryIsExecutableFile = false;
  try {
    const binaryStats = statSync(binary);
    binaryIsExecutableFile = binaryStats.isFile() && (binaryStats.mode & 0o111) !== 0;
  } catch {
    binaryIsExecutableFile = false;
  }
  if (!binaryIsExecutableFile) {
    throw new Error('OSAC_REGISTRATION_HOLD_BIN is not an executable regular file.');
  }
  return {
    binary,
    kubeconfig,
    context,
    // Controller identities match the installer's rendered controller
    // Deployment; every one of them stays overridable for non-default
    // deployments because guessing wrong would restart the wrong controller.
    namespace: process.env.OSAC_REGISTRATION_HOLD_NAMESPACE || 'osac',
    deployment: process.env.OSAC_REGISTRATION_HOLD_DEPLOYMENT || 'fulfillment-controller',
    container: process.env.OSAC_REGISTRATION_HOLD_CONTAINER || 'controller',
    serviceAccount: process.env.OSAC_REGISTRATION_HOLD_SERVICE_ACCOUNT || 'default',
    journalDir:
      process.env.OSAC_REGISTRATION_HOLD_JOURNAL_DIR ||
      process.env.OSAC_STORAGE_E2E_RUN_DIR ||
      tmpdir(),
    lifetimeMinutes: parseLifetimeMinutes(process.env.OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES),
  };
};

/** Human-readable skip reason for the spec when the flow is not configured. */
export const registrationHoldNotRunReason =
  'OSAC_REGISTRATION_HOLD_BIN is not set, so the opt-in registration-hold fixture is not configured for this run; the held-registration journey is reported as not run.';

const lifetimeRangeError =
  'OSAC_REGISTRATION_HOLD_LIFETIME_MINUTES must be an integer between 6 and 10 ' +
  'for this journey: the admission check needs 240 s of lease remaining and the ' +
  'pending-observation check 300 s, so a shorter lease cannot complete even with ' +
  'an instant create (the default 8 fits typical clusters; use 10 when rollouts are slow).';

const parseLifetimeMinutes = (raw: string | undefined): number => {
  if (raw === undefined || raw === '') {
    return DEFAULT_LIFETIME_MINUTES;
  }
  // Only a plain decimal integer is accepted: Number() would also accept
  // whitespace and fractions, whose meaning for a lease deadline would be
  // invisible in a failure report.
  if (!/^\d+$/.test(raw)) {
    throw new Error(lifetimeRangeError);
  }
  const parsed = Number.parseInt(raw, 10);
  if (parsed < MINIMUM_LIFETIME_MINUTES || parsed > MAXIMUM_LIFETIME_MINUTES) {
    throw new Error(lifetimeRangeError);
  }
  return parsed;
};

/** Creates the fresh, private per-run journal directory for one reservation. */
const createPrivateDirectory = async (parent: string): Promise<string> => {
  // Resolve to an absolute parent first: the real fixture rejects relative
  // journal paths on every action, and mkdtemp would otherwise silently
  // produce one when OSAC_REGISTRATION_HOLD_JOURNAL_DIR itself is relative.
  const absoluteParent = resolve(parent);
  // A fresh subdirectory per reservation: install refuses to reuse a journal,
  // and abort recovery must be able to identify exactly one reservation.
  // mkdtemp(3) always creates the directory 0700 on POSIX; the mode is
  // re-verified below instead of being trusted.
  let directory: string;
  try {
    directory = await mkdtemp(join(absoluteParent, 'osac-registration-hold-'));
  } catch {
    // The parent may be missing or unwritable; do not echo its path because
    // it comes from the environment.
    throw new Error('The registration-hold journal directory could not be created.');
  }
  // Re-check the mode instead of trusting the creation flags: the parent can
  // live on a filesystem or mount that relaxes permissions after creation.
  const { mode } = await stat(directory);
  if ((mode & 0o077) !== 0) {
    throw new Error('The registration-hold journal directory is not private (mode 0700).');
  }
  return directory;
};

/**
 * Turns a raw execFile failure into a sanitized Error: names the action and
 * carries only the fixture's own stderr, never the command line (which
 * embeds the kubeconfig path) or spawn details from the environment.
 */
const describeFixtureFailure = (action: FixtureAction, error: unknown): Error => {
  const failure = error as NodeJS.ErrnoException & {
    stderr?: string;
    killed?: boolean;
    signal?: string | null;
  };
  // Spawn-level failures are classified by code; Node's own message embeds
  // the full argv, so it is never used.
  if (failure.code === 'ENOENT') {
    return new Error(
      `The registration-hold fixture binary could not be found for '${action}'; check OSAC_REGISTRATION_HOLD_BIN.`,
    );
  }
  if (failure.code === 'EACCES') {
    return new Error(
      `The registration-hold fixture binary is not executable for '${action}'; check OSAC_REGISTRATION_HOLD_BIN.`,
    );
  }
  if (failure.killed && failure.signal) {
    return new Error(
      `The registration-hold fixture '${action}' command exceeded its per-call timeout.`,
    );
  }
  // The fixture sanitizes its stderr by contract; trim and cap it so a
  // pathological message cannot flood the report.
  const detail = failure.stderr?.trim().slice(0, STDERR_LIMIT);
  return new Error(
    detail
      ? `The registration-hold fixture '${action}' failed: ${detail}`
      : `The registration-hold fixture '${action}' failed without reporting a reason.`,
  );
};

/** Verifies the fixture's documented success line for one action. */
const verifyFixtureOutput = (action: FixtureAction, stdout: string): void => {
  // The fixture prints exactly {"action":"<action>","result":"ok"} on success.
  // A zero exit code with different output means the action did not complete
  // as documented; the output itself is never echoed because a misbehaving
  // binary could print anything, including sensitive material.
  let parsed: unknown;
  try {
    parsed = JSON.parse(stdout);
  } catch {
    throw new Error(`The registration-hold fixture reported unexpected output for '${action}'.`);
  }
  const reported = parsed as { action?: unknown; result?: unknown } | null;
  if (
    typeof reported !== 'object' ||
    reported === null ||
    reported.action !== action ||
    reported.result !== 'ok'
  ) {
    throw new Error(`The registration-hold fixture reported unexpected output for '${action}'.`);
  }
};

const sleep = async (ms: number): Promise<void> => {
  await new Promise((resolve) => {
    setTimeout(resolve, ms);
  });
};

/**
 * Arm failed and the fixture's rollback (release plus cleanup) did not
 * complete, so fixture objects may still exist and the controller may still
 * hold registration. Nothing else may be cleaned up as if the run had been
 * healthy: the journal requires an operator, and callers retain resources
 * when they see this error.
 */
export class RegistrationHoldArmUnresolved extends Error {
  constructor(
    original: unknown,
    /** The rollback failure, with its own sanitized message. */
    readonly rollbackFailure: Error,
    /** The fixture journal an operator must inspect. */
    readonly journalPath: string,
  ) {
    const originalMessage = original instanceof Error ? original.message : String(original);
    super(
      `${originalMessage} The rollback after the failed arm did not complete: ` +
        `${rollbackFailure.message} Preserve the registration-hold journal for recovery.`,
    );
    this.name = 'RegistrationHoldArmUnresolved';
  }
}

export class RegistrationHold {
  readonly expiresAt: Date;
  readonly journalPath: string;
  private released = false;
  private cleaned = false;

  private constructor(
    private readonly settings: RegistrationHoldSettings,
    journalDirectory: string,
    expiresAt: Date,
  ) {
    // The fixture creates this file itself with mode 0o600 on install; the
    // harness only owns the private directory around it.
    this.journalPath = join(journalDirectory, 'registration-hold.json');
    this.expiresAt = expiresAt;
  }

  /**
   * install plus a bounded retry of ready (default deadline 180 s, 3 s
   * interval). Never returns an armed hold without a successful ready. On
   * any failure after install started it attempts release and cleanup via
   * the journal and rethrows the original failure.
   *
   * The third parameter exists for the helper tests, which shorten the retry
   * cadence; production callers can omit it.
   */
  static async arm(
    settings: RegistrationHoldSettings,
    target: HoldTarget,
    options: { readyDeadlineMs?: number; intervalMs?: number } = {},
  ): Promise<RegistrationHold> {
    validateHoldTarget(target);
    // A fresh private directory per reservation keeps one run's journal from
    // ever being reused or shared with another run.
    const journalDirectory = await createPrivateDirectory(settings.journalDir);
    // The lease window is measured from immediately before install so this
    // absolute expiry is never later than the fixture's own armedAt.
    const armedAt = Date.now();
    const hold = new RegistrationHold(
      settings,
      journalDirectory,
      new Date(armedAt + settings.lifetimeMinutes * 60_000),
    );
    try {
      await hold.run('install', [
        `--run-id=${target.runId}`,
        `--tenant=${target.tenant}`,
        `--project=${target.project}`,
        `--vm-name=${target.vmName}`,
        `--lifetime=${settings.lifetimeMinutes}m`,
      ]);
      // ready is a single bounded check by fixture contract; the bounded
      // retry lives here, and the VM must not be created before it succeeds.
      await hold.retry(
        'ready',
        options.readyDeadlineMs ?? DEFAULT_READY_DEADLINE_MS,
        options.intervalMs ?? DEFAULT_READY_INTERVAL_MS,
        [],
      );
    } catch (error) {
      // Install has started, so the journal and possibly fixture objects
      // exist: roll back through the same journal. When the rollback itself
      // fails, wrap the original failure so the caller can refuse to clean
      // anything else up — the unresolved fixture needs an operator.
      const rollbackFailure = await hold.abandon();
      if (rollbackFailure) {
        throw new RegistrationHoldArmUnresolved(error, rollbackFailure, hold.journalPath);
      }
      throw error;
    }
    return hold;
  }

  /** Milliseconds of lease left (never negative). */
  remainingMs(): number {
    // Never negative: past expiry the lease is over, and a negative
    // remainder would read as a huge unsigned wait to size-only callers.
    return Math.max(0, this.expiresAt.getTime() - Date.now());
  }

  /**
   * bind with bounded retry (default 60 s deadline, 2 s interval) until the
   * controller's binding of this VM ID is observed. The second parameter
   * exists for the helper tests, which shorten the retry cadence.
   */
  async bind(
    vmId: string,
    options: { deadlineMs?: number; intervalMs?: number } = {},
  ): Promise<void> {
    // The controller binds asynchronously after the VM is created; each
    // invocation is one verification attempt, so the loop is the retry.
    if (!vmId) {
      throw new Error('The registration-hold binding requires the returned public VM ID.');
    }
    await this.retry(
      'bind',
      options.deadlineMs ?? DEFAULT_BIND_DEADLINE_MS,
      options.intervalMs ?? DEFAULT_BIND_INTERVAL_MS,
      [`--vm-id=${vmId}`],
    );
  }

  /** Idempotent; safe to call from a finally block, including after expiry or after cleanup. */
  async release(): Promise<void> {
    // After cleanup the fixture objects are gone, and a repeat release must
    // not fail a finally block that already ran.
    if (this.cleaned || this.released) {
      return;
    }
    // A failure keeps released false so a later call can retry the release.
    await this.run('release', []);
    this.released = true;
  }

  /**
   * Idempotent; safe to call from a finally block, including after expiry or after cleanup. The
   * options parameter exists for the helper tests, which shorten the retry
   * cadence; production callers can omit it.
   */
  async cleanup(
    guard: { vmAndVolumesAbsent: true },
    options: { deadlineMs?: number; intervalMs?: number } = {},
  ): Promise<void> {
    // The guard orders fixture removal strictly after VM ownership cleanup;
    // refuse anything but the exact confirmed value before any CLI call.
    if (guard?.vmAndVolumesAbsent !== true) {
      throw new Error(
        'Registration-hold cleanup requires { vmAndVolumesAbsent: true } after verifying the run-owned VM and its Volumes are absent.',
      );
    }
    if (this.cleaned) {
      return;
    }
    // Release first so a held VM can never resume registration after the
    // fixture objects are removed.
    await this.release();
    // Cleanup verifies the unconfigured controller rollout, which is another
    // full rollout; the fixture reports a not-ready rollout as a failure and
    // its contract requires a bounded harness retry, so a transient rollout
    // never strands the fixture.
    await this.retry(
      'cleanup',
      options.deadlineMs ?? DEFAULT_CLEANUP_DEADLINE_MS,
      options.intervalMs ?? DEFAULT_CLEANUP_INTERVAL_MS,
      [],
    );
    this.cleaned = true;
  }

  /** Runs one fixture action once with fully explicit arguments. */
  private async run(action: FixtureAction, extraArgs: readonly string[]): Promise<void> {
    // Every value is an explicit flag: the fixture has no ambient fallbacks,
    // and an argv array through execFile cannot be reshaped by a shell even
    // if a value contains spaces or metacharacters.
    const args = [
      `--action=${action}`,
      `--kubeconfig=${this.settings.kubeconfig}`,
      `--context=${this.settings.context}`,
      `--namespace=${this.settings.namespace}`,
      `--deployment=${this.settings.deployment}`,
      `--container=${this.settings.container}`,
      `--service-account=${this.settings.serviceAccount}`,
      `--journal=${this.journalPath}`,
      `--timeout=${FIXTURE_OPERATION_TIMEOUT_MS / 1000}s`,
      ...extraArgs,
    ];
    let stdout: string;
    try {
      ({ stdout } = await execFileAsync(this.settings.binary, args, {
        timeout: EXEC_TIMEOUT_MS,
        maxBuffer: 1024 * 1024,
      }));
    } catch (error) {
      throw describeFixtureFailure(action, error);
    }
    verifyFixtureOutput(action, stdout);
  }

  /** Retries one single-check action until it succeeds or the deadline passes. */
  private async retry(
    action: 'ready' | 'bind' | 'cleanup',
    deadlineMs: number,
    intervalMs: number,
    extraArgs: readonly string[],
  ): Promise<void> {
    const deadline = Date.now() + deadlineMs;
    // The first attempt always runs, so even a very short deadline performs
    // the check once; attempts stop once the deadline is spent.
    let lastFailure: Error | undefined;
    for (;;) {
      try {
        await this.run(action, extraArgs);
        return;
      } catch (error) {
        lastFailure = error as Error;
      }
      // Do not start another attempt once the caller's deadline is spent:
      // every further try would run inside the VM creation window the hold
      // exists to control.
      if (Date.now() >= deadline) {
        throw lastFailure;
      }
      await sleep(intervalMs);
    }
  }

  /**
   * Best-effort release plus cleanup after a failed arm. Returns the
   * rollback failure when it did not complete: the caller must surface it,
   * because the fixture objects may still exist and only the journal names
   * them.
   */
  private async abandon(): Promise<Error | undefined> {
    // Roll back through the same journal: install checkpoints every object
    // it creates, so release followed by cleanup is safe even when install
    // itself failed midway. A rollback failure must not mask the original
    // arm failure, so it is returned for the caller to wrap; the journal's
    // path is surfaced on stderr for recovery.
    try {
      await this.release();
      // Cleanup verifies the unconfigured controller rollout and reports an
      // in-progress rollout as a failure, so a single call can misclassify a
      // normal rollout as an unresolved rollback and strand the fixture for
      // an operator. Retry with the same bounded deadline as the regular
      // cleanup path.
      await this.retry('cleanup', DEFAULT_CLEANUP_DEADLINE_MS, DEFAULT_CLEANUP_INTERVAL_MS, []);
      this.cleaned = true;
      return undefined;
    } catch (rollbackError) {
      const failure =
        rollbackError instanceof Error ? rollbackError : new Error(String(rollbackError));
      process.stderr.write(
        `Registration-hold rollback after a failed arm did not complete (${failure.message}); preserve the journal at ${this.journalPath} for recovery.\n`,
      );
      return failure;
    }
  }
}

/** Refuses an unusable reservation before anything is created. */
const validateHoldTarget = (target: HoldTarget): void => {
  // The run ID becomes a Kubernetes label value on the fixture objects, so
  // it must already be label-safe; the fixture would otherwise fail only
  // after the controller restart.
  if (!/^[a-z0-9][a-z0-9-]{0,62}$/.test(target.runId)) {
    throw new Error(
      'The registration-hold run ID must be label-safe: lowercase alphanumerics and hyphens, at most 63 characters, starting with an alphanumeric.',
    );
  }
  // The fixture selects the VM by the exact tenant/project/name, so the
  // tenant and VM name cannot be defaulted or trimmed.
  if (!target.tenant) {
    throw new Error('The registration-hold target requires the exact public tenant name.');
  }
  if (!target.vmName) {
    throw new Error('The registration-hold target requires the run-owned VM name.');
  }
  // The project may legitimately be an empty string: it is part of the exact
  // selection and must be forwarded to the fixture as-is.
};
