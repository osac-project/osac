/**
 * Run-owned tenant sessions for the VM storage suite (OSAC-9684).
 *
 * Owns the one provisioning path every storage test starts from: a fresh
 * tenant with its own user and SSH key (StorageTenantFixture) and the
 * session config the test then acts as. Keeping the path here means the
 * spec never repeats the provisioning step and the fixture-owned tenants
 * have exactly one owner. finishOwnedTenants is the single owner of the
 * tenant teardown and its retain-on-uncertainty rule: afterEach drains the
 * registry through it, newest-first, and when anything failed it keeps the
 * tenants (disposing only their browser sessions) for manual recovery.
 *
 * Consumed by storage.vm.spec.ts; provisioning talks to a live cluster and
 * identity provider, so it has no hermetic helper spec.
 */

import { type Browser, type Page, test } from '@playwright/test';

import { getStorageFixtureSettings, getStorageUserConfig } from './storage_env';
import { StorageTenantFixture } from './storage_tenant_fixture';
import { type StorageVmConfig } from './storage_vm_flow';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';

/** The tenant-user session configuration; the fixture fills in the rest. */
export const configured = (): StorageVmConfig => getStorageUserConfig();

// Registry of fixture-owned tenants, drained by afterEach newest-first.
const tenants: StorageTenantFixture[] = [];

/** Drain the tenant registry so afterEach cleans each tenant exactly once, newest first. */
export const takeTenants = (): StorageTenantFixture[] => {
  const owned = [...tenants].reverse();
  tenants.length = 0;
  return owned;
};

/**
 * Provision a run-owned tenant (with its own user and SSH key) and return
 * the session config that tests use to act as that user. Skips the suite
 * when the fixture settings are incomplete, naming what is missing.
 */
export const prepareConfig = async (
  browser: Browser,
  page: Page,
  config: StorageVmConfig,
): Promise<StorageVmConfig> => {
  const settings = getStorageFixtureSettings(config.tier);
  test.skip(
    !settings.baseURL ||
      !settings.adminUsername ||
      !settings.adminPassword ||
      !settings.idpURL ||
      !settings.idpUsername ||
      !settings.idpPassword ||
      !config.catalog ||
      !config.instanceType ||
      !config.diskImage ||
      !config.tier,
    'Automatic tenant setup requires provider and identity-provider credentials and VM prerequisites.',
  );
  const tenant = new StorageTenantFixture(browser, page, settings);
  tenants.push(tenant);
  const credentials = await tenant.setup();
  // The project defaults to Root so the wizard preselects it; the SSH key is
  // the fixture's throwaway key so the VM is reachable only by this run.
  return {
    ...config,
    ...credentials,
    project: config.project || 'Root',
    sshKey: tenant.sshName,
    tenant: tenant.name,
    sessionReady: true,
  };
};

/**
 * Drain the tenant registry for afterEach: delete each run-owned tenant as
 * a reported step when nothing before it failed; otherwise retain it for
 * recovery and dispose only its browser sessions. This is the single owner
 * of the retain-on-uncertainty rule — a tenant whose cleanup is not
 * known-safe keeps its journals and its resources, because deleting a
 * tenant with uncertain state destroys evidence. Failures are collected
 * into `errors` for the caller to report; this never throws.
 */
export const finishOwnedTenants = async (flow: string, errors: unknown[]): Promise<void> => {
  // Tenants only when every prior cleanup succeeded; otherwise keep them
  // for a human, since deleting a tenant with uncertain state destroys
  // evidence.
  const retain = errors.length > 0;
  for (const tenant of takeTenants()) {
    try {
      if (retain) {
        process.stderr.write(`Tenant retained for recovery: ${tenant.journal}\n`);
        await testStep(flow, `Retain the run-owned tenant "${tenant.name}" for recovery`, () =>
          tenant.dispose(),
        );
      } else {
        await testStep(flow, `Delete the run-owned tenant "${tenant.name}"`, () =>
          tenant.cleanup(),
        );
      }
    } catch (error) {
      process.stderr.write(`Tenant recovery record: ${tenant.journal}\n`);
      errors.push(error);
    }
  }
};

/**
 * Provision a run-owned tenant and user as a reported step and return the
 * session config the test acts as. `label` names the step so a multi-tenant
 * test can distinguish its sessions.
 */
export const provisionTenant = async (
  browser: Browser,
  page: Page,
  flow: string,
  label = 'Provision a run-owned tenant and user',
): Promise<StorageVmConfig> =>
  testStep(flow, label, () => prepareConfig(browser, page, configured()));
