import { type Browser, type BrowserContext, type Page, expect } from '@playwright/test';
import { generateKeyPairSync, randomUUID } from 'node:crypto';
import { rename, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import {
  type OwnedStorageUser,
  StorageIdentityProvider,
  type StorageUserCredentials,
} from './storage_identity';
import { connectPost } from '../../../../../libs/test-utils/src/general/connect';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { openTenantsPage } from '../../../../../libs/test-utils/src/main.page';
import {
  type TenantIdentity,
  expectTenantNotToExist,
  expectTenantToBeSynced,
  openCreateTenantPage,
  submitTenantAndReadIdentity,
} from '../../../../../libs/test-utils/src/tenants.page';
import { prepareVmTenant, readOwnedTenant } from '../../shared/vm_tenant_setup';

const privateTenants = '/api/fulfillment/osac.private.v1.Tenants';
const privateUsers = '/api/fulfillment/osac.private.v1.Users';
const publicSecrets = '/api/fulfillment/osac.public.v1.Secrets';
const cleanupTimeout = 300_000;

interface SecretIdentity {
  id: string;
  name: string;
  tenant: string;
  project: string;
}

interface SecretRecord {
  id?: string;
  metadata?: { name?: string; tenant?: string; project?: string };
}

interface OsacUserRecord {
  id?: string;
  metadata?: { tenant?: string; creationTimestamp?: string };
  spec?: { username?: string };
  status?: { keycloakUserId?: string };
}

interface OsacUserIdentity {
  id: string;
  creationTimestamp: string;
  tenant: string;
  username: string;
  keycloakUserId: string;
}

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

const encodeSshField = (value: Buffer): Buffer => {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(value.length);
  return Buffer.concat([length, value]);
};

const newPublicKey = (): string => {
  const { publicKey } = generateKeyPairSync('ed25519');
  const encoded = Buffer.from(publicKey.export({ format: 'der', type: 'spki' }));
  const key = Buffer.concat([
    encodeSshField(Buffer.from('ssh-ed25519')),
    encodeSshField(encoded.subarray(encoded.length - 32)),
  ]);
  return `ssh-ed25519 ${key.toString('base64')} osac-storage-e2e`;
};

/** Owns one tenant and one non-admin identity; journal contains no credentials. */
export class StorageTenantFixture {
  readonly name = `storage-e2e-${randomUUID().replace(/-/g, '').slice(0, 16)}`;
  readonly sshName = `${this.name}-ssh`;
  readonly journal = path.join(
    process.env.OSAC_STORAGE_E2E_RUN_DIR ?? tmpdir(),
    `${this.name}-tenant-ownership.json`,
  );
  private tenant?: TenantIdentity;
  private tenantPending = false;
  private tenantDeleted = false;
  private user?: OwnedStorageUser;
  private userLoginStarted = false;
  private osacUser?: OsacUserIdentity;
  private secret?: SecretIdentity;
  private secretPending = false;
  private adminContext?: BrowserContext;
  private adminPage?: Page;
  private identityProvider?: StorageIdentityProvider;

  constructor(
    private readonly browser: Browser,
    private readonly userPage: Page,
    private readonly settings: StorageFixtureSettings,
  ) {}

  private async record(initial = false): Promise<void> {
    const contents = JSON.stringify({
      name: this.name,
      tenant: this.tenant,
      tenantPending: this.tenantPending,
      tenantDeleted: this.tenantDeleted,
      user: this.user,
      userLoginStarted: this.userLoginStarted,
      osacUser: this.osacUser,
      secret: this.secret,
      secretPending: this.secretPending,
    });
    if (initial) {
      await writeFile(this.journal, contents, { mode: 0o600, flag: 'wx' });
      return;
    }
    const pending = `${this.journal}.${randomUUID()}.pending`;
    await writeFile(pending, contents, { mode: 0o600, flag: 'wx' });
    await rename(pending, this.journal);
  }

  private async verifyTenant(): Promise<void> {
    if (!this.tenant || !this.adminPage) {
      throw new Error('Tenant ownership is unavailable; operation refused.');
    }
    await readOwnedTenant(this.adminPage, this.tenant);
  }

  private async captureOsacUser(): Promise<void> {
    if (!this.user?.id || !this.tenant || !this.adminPage) {
      throw new Error('User ownership is incomplete; OSAC user lookup refused.');
    }
    const { username, id: keycloakUserId } = this.user;
    const tenant = this.tenant.id;
    const page = this.adminPage;
    let found: OsacUserIdentity | undefined;
    await expect
      .poll(
        async () => {
          const result = await connectPost<{ items?: OsacUserRecord[]; total?: number }>(
            page,
            `${privateUsers}/List`,
            {
              filter: `this.spec.username == ${JSON.stringify(username)} && this.metadata.tenant == ${JSON.stringify(tenant)}`,
              limit: 2,
            },
          );
          const items = result.items ?? [];
          if (items.length > 1 || (result.total !== undefined && result.total > 1)) {
            throw new Error('More than one OSAC user matched; cleanup refused.');
          }
          const user = items[0];
          if (!user) {
            return false;
          }
          if (user.spec?.username !== username || user.metadata?.tenant !== tenant) {
            throw new Error('OSAC user identity did not match; cleanup refused.');
          }
          if (user.status?.keycloakUserId && user.status.keycloakUserId !== keycloakUserId) {
            throw new Error('OSAC user is linked to another identity; cleanup refused.');
          }
          if (!user.id || !user.metadata.creationTimestamp || !user.status?.keycloakUserId) {
            return false;
          }
          found = {
            id: user.id,
            creationTimestamp: user.metadata.creationTimestamp,
            tenant,
            username,
            keycloakUserId,
          };
          return true;
        },
        { timeout: 120_000, intervals: [1_000, 2_000, 5_000] },
      )
      .toBe(true);
    if (!found) {
      throw new Error('OSAC user identity was not captured.');
    }
    this.osacUser = found;
    await this.record();
  }

  async setup(): Promise<StorageUserCredentials> {
    await this.record(true);
    this.adminContext = await this.browser.newContext({
      baseURL: this.settings.baseURL,
      ignoreHTTPSErrors: this.settings.ignoreHTTPSErrors,
    });
    this.adminPage = await this.adminContext.newPage();
    await openAndLogin(
      this.adminPage,
      '/',
      this.settings.adminUsername,
      this.settings.adminPassword,
      'admin',
    );
    await openTenantsPage(this.adminPage);
    await expectTenantNotToExist(this.adminPage, this.name);
    await openCreateTenantPage(this.adminPage);
    this.tenantPending = true;
    await this.record();
    this.tenant = await submitTenantAndReadIdentity(this.adminPage, this.name);
    this.tenantPending = false;
    await this.record();
    await this.adminPage.goto('/admin/tenants');
    await expectTenantToBeSynced(this.adminPage, this.name, '', 120_000);
    await prepareVmTenant(this.adminPage, this.tenant, this.settings.storageTier);

    this.identityProvider = await StorageIdentityProvider.create(
      this.settings.idpURL,
      this.settings.idpUsername,
      this.settings.idpPassword,
      this.settings.ignoreHTTPSErrors,
    );
    const username = `${this.name}-user`;
    const credentials = await this.identityProvider.createUser(
      this.tenant,
      username,
      () => this.verifyTenant(),
      async (user) => {
        this.user = { ...user };
        await this.record();
      },
    );
    this.userLoginStarted = true;
    await this.record();
    await openAndLogin(
      this.userPage,
      '/',
      credentials.username,
      credentials.password,
      'tenant_user',
    );
    await this.captureOsacUser();

    this.secretPending = true;
    await this.record();
    const secretName = this.sshName;
    const result = await connectPost<{ object?: SecretRecord }>(
      this.userPage,
      `${publicSecrets}/Create`,
      {
        object: {
          metadata: { name: secretName },
          type: 'SECRET_TYPE_SSH_PUBLIC_KEY',
          data: { public_key: Buffer.from(newPublicKey()).toString('base64') },
        },
      },
    );
    const secret = result.object;
    if (secret?.id) {
      this.secret = {
        id: secret.id,
        name: secretName,
        tenant: secret.metadata?.tenant ?? '',
        project: secret.metadata?.project ?? '',
      };
      await this.record();
    }
    if (
      !this.secret ||
      secret?.metadata?.name !== secretName ||
      this.secret.tenant !== this.tenant.id ||
      this.secret.project !== ''
    ) {
      throw new Error('Created SSH secret ownership could not be verified.');
    }
    this.secretPending = false;
    await this.record();
    return credentials;
  }

  /** Called only after all fixture-owned VMs have been verified absent. */
  async cleanup(): Promise<void> {
    try {
      if (this.tenantPending || this.secretPending) {
        throw new Error('A resource creation outcome is uncertain; tenant cleanup refused.');
      }
      if (!this.tenant) {
        return;
      }
      await this.verifyTenant();
      if (this.secret) {
        const result = await connectPost<{ object?: SecretRecord }>(
          this.userPage,
          `${publicSecrets}/Get`,
          { id: this.secret.id },
        );
        const current = result.object;
        if (
          current?.id !== this.secret.id ||
          current.metadata?.name !== this.secret.name ||
          current.metadata?.tenant !== this.secret.tenant ||
          (current.metadata?.project ?? '') !== this.secret.project
        ) {
          throw new Error('SSH secret ownership changed; cleanup refused.');
        }
        const secretId = this.secret.id;
        await connectPost(this.userPage, `${publicSecrets}/Delete`, { id: secretId });
        await expect
          .poll(
            async () => {
              const response = await this.userPage.request.post(
                new URL(`${publicSecrets}/Get`, this.userPage.url()).href,
                {
                  data: { id: secretId },
                  headers: { 'Connect-Protocol-Version': '1' },
                },
              );
              try {
                if (response.status() !== 200 && response.status() !== 404) {
                  throw new Error(`SSH secret verification returned HTTP ${response.status()}.`);
                }
                if (response.status() === 404) {
                  const body: unknown = await response.json().catch(() => null);
                  if (
                    typeof body !== 'object' ||
                    body === null ||
                    !('code' in body) ||
                    body.code !== 'not_found' ||
                    'object' in body
                  ) {
                    throw new Error('SSH secret absence could not be verified.');
                  }
                }
                return response.status();
              } finally {
                await response.dispose();
              }
            },
            { timeout: cleanupTimeout, intervals: [1_000, 2_000, 5_000] },
          )
          .toBe(404);
      }
      if (this.user) {
        if (!this.identityProvider) {
          throw new Error('Identity-provider access is unavailable; cleanup refused.');
        }
        const recordUser = async (user: OwnedStorageUser) => {
          this.user = { ...user };
          await this.record();
        };
        if (this.userLoginStarted) {
          if (!this.osacUser) {
            await this.captureOsacUser();
          }
          const owned = this.osacUser;
          if (!owned || !this.adminPage) {
            throw new Error('OSAC user ownership is unavailable.');
          }
          await this.identityProvider.verifyUser(this.user, () => this.verifyTenant());
          const current = await connectPost<{ object?: OsacUserRecord }>(
            this.adminPage,
            `${privateUsers}/Get`,
            { id: owned.id },
          );
          if (
            current.object?.id !== owned.id ||
            current.object.metadata?.creationTimestamp !== owned.creationTimestamp ||
            current.object.metadata?.tenant !== owned.tenant ||
            current.object.spec?.username !== owned.username ||
            current.object.status?.keycloakUserId !== owned.keycloakUserId
          ) {
            throw new Error('OSAC user identity did not match; cleanup refused.');
          }
          const adminPage = this.adminPage;
          await connectPost(adminPage, `${privateUsers}/Delete`, { id: owned.id });
          await expect
            .poll(
              async () => {
                const response = await adminPage.request.post(
                  new URL(`${privateUsers}/Get`, adminPage.url()).href,
                  { data: { id: owned.id }, headers: { 'Connect-Protocol-Version': '1' } },
                );
                try {
                  if (response.status() === 404) {
                    const body: unknown = await response.json().catch(() => null);
                    if (
                      typeof body !== 'object' ||
                      body === null ||
                      !('code' in body) ||
                      body.code !== 'not_found' ||
                      'object' in body
                    ) {
                      throw new Error('OSAC user absence could not be verified.');
                    }
                  } else if (response.status() !== 200) {
                    throw new Error(`OSAC user verification returned HTTP ${response.status()}.`);
                  }
                  return response.status();
                } finally {
                  await response.dispose();
                }
              },
              { timeout: cleanupTimeout, intervals: [1_000, 2_000, 5_000] },
            )
            .toBe(404);
          await this.identityProvider.waitForUserDeletion(this.user, recordUser);
        } else {
          await this.identityProvider.deleteUser(this.user, () => this.verifyTenant(), recordUser);
        }
      }
      await this.verifyTenant();
      if (!this.adminPage) {
        throw new Error('Provider session is unavailable; cleanup refused.');
      }
      const adminPage = this.adminPage;
      const tenantId = this.tenant.id;
      await connectPost(adminPage, `${privateTenants}/Delete`, { id: tenantId });
      await expect
        .poll(
          async () => {
            const response = await adminPage.request.post(
              new URL(`${privateTenants}/Get`, adminPage.url()).href,
              { data: { id: tenantId }, headers: { 'Connect-Protocol-Version': '1' } },
            );
            try {
              if (response.status() !== 200 && response.status() !== 404) {
                throw new Error(`Tenant verification returned HTTP ${response.status()}.`);
              }
              if (response.status() === 404) {
                const body: unknown = await response.json().catch(() => null);
                if (
                  typeof body !== 'object' ||
                  body === null ||
                  !('code' in body) ||
                  body.code !== 'not_found' ||
                  'object' in body
                ) {
                  throw new Error('Tenant absence could not be verified.');
                }
              }
              return response.status();
            } finally {
              await response.dispose();
            }
          },
          { timeout: cleanupTimeout, intervals: [1_000, 2_000, 5_000] },
        )
        .toBe(404);
      this.tenantDeleted = true;
      await this.record();
    } finally {
      await this.dispose();
    }
  }

  async dispose(): Promise<void> {
    await this.identityProvider?.dispose();
    await this.adminContext?.close();
  }
}
