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
    !password ||
    process.env.OSAC_STORAGE_E2E_ALLOW_CREATE_DELETE !== 'true'
  ) {
    throw new Error(
      'Automatic Storage prerequisites require administrator credentials, an LVMS tier and create/delete authorization.',
    );
  }
  return { runDir, runToken, catalog, image, instanceType, tier, username, password };
};

export interface StorageUserConfig {
  username: string;
  password: string;
  catalog: string;
  project: string;
  instanceType: string;
  diskImage: string;
  tier: string;
}

export const getStorageUserConfig = (): StorageUserConfig => ({
  username: process.env.OSAC_STORAGE_E2E_USERNAME ?? '',
  password: process.env.OSAC_STORAGE_E2E_PASSWORD ?? '',
  catalog: process.env.OSAC_STORAGE_E2E_CATALOG ?? '',
  project: process.env.OSAC_STORAGE_E2E_PROJECT ?? '',
  instanceType: process.env.OSAC_STORAGE_E2E_INSTANCE_TYPE ?? '',
  diskImage: process.env.OSAC_STORAGE_E2E_DISK_IMAGE ?? '',
  tier: process.env.OSAC_STORAGE_E2E_TIER ?? '',
});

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
