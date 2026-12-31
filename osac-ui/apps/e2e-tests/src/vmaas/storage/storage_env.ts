/**
 * Environment contract for the VM storage suite (flow tag vmaas_storage).
 *
 * The Playwright configuration generates the run-scoped variables at startup
 * (per-run UUIDs and the run directory); the caller supplies the deployment
 * and identity-provider credentials. Missing settings are handled by role:
 * the run-scoped configuration and provider-admin credentials are hard
 * requirements, so requireStoragePrerequisiteSettings throws when one is
 * absent — provisioning refuses to guess — while incomplete deployment or
 * identity-provider credentials make the tenant provisioning skip the
 * suite's tests with an explanation instead of failing halfway through
 * setup. Check the skipped-test reason if nothing ran.
 *
 * Generated per run by playwright.config.ts (never set by hand):
 *   OSAC_STORAGE_E2E_RUN_DIR       directory for this run's journals
 *   OSAC_STORAGE_E2E_RUN_TOKEN     token tying journals to this run
 *   OSAC_STORAGE_E2E_CATALOG       run-owned catalog item name
 *   OSAC_STORAGE_E2E_DISK_IMAGE    run-owned disk image name
 *   OSAC_STORAGE_E2E_INSTANCE_TYPE run-owned instance type name
 *
 * Supplied by run-ui-e2e.sh (from extravars or the environment):
 *   OSAC_STORAGE_E2E_TIER          the deployment's ready LVMS tier
 *                                  (extravars key storage_e2e.tier)
 *
 * Required from the environment:
 *   OSAC_UI_BASE_URL               the deployed UI, e.g. https://osac-ui-osac.apps…
 *   OSAC_ADMIN_USERNAME            provider-admin browser login
 *   OSAC_ADMIN_PASSWORD            provider-admin browser login
 *   OSAC_STORAGE_E2E_IDP_URL       Keycloak origin only, e.g.
 *                                  https://keycloak-keycloak.apps… — no path
 *   OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME  Keycloak realm administrator
 *   OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD  Keycloak realm administrator
 *   IGNORE_HTTPS_ERRORS=true       for lab routes with a self-signed CA
 *
 * The Keycloak realm administrator is the cluster's master-realm admin (the
 * osac realm's users are provisioned through the Keycloak Admin API, the
 * same path OSAC itself uses — the OSAC Users API only links identities that
 * already exist). On the lab clusters the credentials live in the
 * keycloak-admin-credentials secret in the keycloak namespace.
 */

export interface StoragePrerequisiteSettings {
  runDir: string;
  runToken: string;
  catalog: string;
  image: string;
  instanceType: string;
  tier: string;
  username: string;
  password: string;
}

/** Fail closed: provisioning refuses to guess, so every setting is required. */
export const requireStoragePrerequisiteSettings = (): StoragePrerequisiteSettings => {
  const runDir = process.env.OSAC_STORAGE_E2E_RUN_DIR ?? '';
  const runToken = process.env.OSAC_STORAGE_E2E_RUN_TOKEN ?? '';
  const catalog = process.env.OSAC_STORAGE_E2E_CATALOG ?? '';
  const image = process.env.OSAC_STORAGE_E2E_DISK_IMAGE ?? '';
  const instanceType = process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ?? '';
  const tier = process.env.OSAC_STORAGE_E2E_TIER ?? '';
  const username = process.env.OSAC_ADMIN_USERNAME ?? '';
  const password = process.env.OSAC_ADMIN_PASSWORD ?? '';
  if (
    !runDir ||
    !runToken ||
    !catalog ||
    !image ||
    !instanceType ||
    !tier ||
    !username ||
    !password
  ) {
    throw new Error(
      'Storage prerequisites require the run-scoped configuration and administrator credentials.',
    );
  }
  return { runDir, runToken, catalog, image, instanceType, tier, username, password };
};

/** What a tenant-user test session needs: login, catalog item and VM shape. */
export interface StorageUserConfig {
  username: string;
  password: string;
  catalog: string;
  project: string;
  instanceType: string;
  diskImage: string;
  tier: string;
}

/** The tenant-user session configuration; filled in by the fixture at setup. */
export const getStorageUserConfig = (): StorageUserConfig => ({
  username: process.env.OSAC_STORAGE_E2E_USERNAME ?? '',
  password: process.env.OSAC_STORAGE_E2E_PASSWORD ?? '',
  catalog: process.env.OSAC_STORAGE_E2E_CATALOG ?? '',
  project: process.env.OSAC_STORAGE_E2E_PROJECT ?? '',
  instanceType: process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ?? '',
  diskImage: process.env.OSAC_STORAGE_E2E_DISK_IMAGE ?? '',
  tier: process.env.OSAC_STORAGE_E2E_TIER ?? '',
});

/** Provider-admin and identity-provider settings the tenant fixture runs with. */
export interface StorageFixtureSettings {
  baseURL: string;
  adminUsername: string;
  adminPassword: string;
  idpURL: string;
  idpUsername: string;
  idpPassword: string;
  storageTier: string;
  ignoreHTTPSErrors: boolean;
}

/** Everything the tenant fixture needs; incomplete settings skip the suite. */
export const getStorageFixtureSettings = (tier: string): StorageFixtureSettings => ({
  baseURL: process.env.OSAC_UI_BASE_URL ?? '',
  adminUsername: process.env.OSAC_ADMIN_USERNAME ?? '',
  adminPassword: process.env.OSAC_ADMIN_PASSWORD ?? '',
  idpURL: process.env.OSAC_STORAGE_E2E_IDP_URL ?? '',
  idpUsername: process.env.OSAC_STORAGE_E2E_IDP_ADMIN_USERNAME ?? '',
  idpPassword: process.env.OSAC_STORAGE_E2E_IDP_ADMIN_PASSWORD ?? '',
  storageTier: tier,
  ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
});
