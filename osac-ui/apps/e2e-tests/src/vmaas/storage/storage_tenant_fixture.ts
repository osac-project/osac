/**
 * The suite's provisioning: one run-owned tenant, one non-admin user, one
 * SSH-key secret.
 *
 * Owns the full lifecycle so every test gets a fresh tenant and nothing is
 * ever shared between runs. Every state change is journaled (see
 * storage_journal.ts) before it is attempted and after it settles, so an
 * interrupted test always leaves a record naming exactly what exists.
 * Cleanup refuses to guess: it verifies each resource still matches its
 * journal before deleting it, and accepts only a confirmed not_found as
 * proof of deletion. No credentials are journaled.
 *
 * Consumed by storage_session.ts; provisioning and cleanup drive a deployed
 * cluster and identity provider, so they have no hermetic helper spec.
 */

import { type Browser, type BrowserContext, type Page, expect } from '@playwright/test';
import { generateKeyPairSync, randomUUID } from 'node:crypto';

import { waitForVerifiedAbsence } from './storage_api';
import { type StorageFixtureSettings } from './storage_env';
import {
  type OwnedStorageUser,
  StorageIdentityProvider,
  type StorageUserCredentials,
} from './storage_identity';
import { journalPath, writeJournal } from './storage_journal';
import { connectPost } from '../../../../../libs/test-utils/src/general/connect';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { logProgress } from '../../../../../libs/test-utils/src/general/test_progress';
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
// Log prefix for fixture provisioning and teardown, so the fixture's own
// progress lines read distinctly from the journeys' 'vm-storage' flow.
const flow = 'vm-storage-fixture';
// Teardown waits: on a freshly deployed cluster AAP's delete jobs run cold
// (delete-tenant-cluster-storage observed at 269 s, the whole tenant chain
// at ~8 min), so a 5-minute budget failed a fully-working cleanup. Ten
// minutes covers the observed cold chain with margin; warm teardowns finish
// in ~2-3 minutes regardless.
const cleanupTimeout = 600_000;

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

/** SSH wire encoding for the throwaway ed25519 key this fixture registers. */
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

/** Owns one tenant and one non-admin identity; the journal holds no credentials. */
export class StorageTenantFixture {
  readonly name = `storage-e2e-${randomUUID().replace(/-/g, '').slice(0, 16)}`;
  readonly sshName = `${this.name}-ssh`;
  readonly journal = journalPath(`${this.name}-tenant-ownership.json`);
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

  /** Persist the fixture's ownership state; the journal never holds secrets. */
  private async record(initial = false): Promise<void> {
    await writeJournal(
      this.journal,
      JSON.stringify({
        name: this.name,
        tenant: this.tenant,
        tenantPending: this.tenantPending,
        tenantDeleted: this.tenantDeleted,
        user: this.user,
        userLoginStarted: this.userLoginStarted,
        osacUser: this.osacUser,
        secret: this.secret,
        secretPending: this.secretPending,
      }),
      initial,
    );
  }

  /** The tenant must still exist and match its journal before cleanup acts. */
  private async verifyTenant(): Promise<void> {
    if (!this.tenant || !this.adminPage) {
      throw new Error('Tenant ownership is unavailable; operation refused.');
    }
    await readOwnedTenant(this.adminPage, this.tenant);
  }

  /**
   * Create the tenant through the provider UI: submit it, wait for SYNCED,
   * then run the VM preparation (quota and network defaults) that lets the
   * tenant's user create VMs on the configured storage tier.
   */
  private async createTenant(): Promise<void> {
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
    // A same-named tenant from another run must never be adopted silently;
    // UUID names make a collision practically impossible, but refuse anyway.
    await expectTenantNotToExist(this.adminPage, this.name);
    await openCreateTenantPage(this.adminPage);
    this.tenantPending = true;
    await this.record();
    this.tenant = await submitTenantAndReadIdentity(this.adminPage, this.name);
    this.tenantPending = false;
    await this.record();
    logProgress(flow, `Tenant "${this.name}" created; waiting for it to reach SYNCED.`);
    await this.adminPage.goto('/admin/tenants');
    await expectTenantToBeSynced(this.adminPage, this.name, '', 120_000);
    await prepareVmTenant(this.adminPage, this.tenant, this.settings.storageTier);
    logProgress(flow, `Tenant "${this.name}" is ready for VMs.`);
  }

  /**
   * Create the non-admin user through the Keycloak Admin API (the same
   * path OSAC itself uses — the Users API only links existing identities),
   * log them in through the real UI, and capture the JIT-created OSAC user
   * record so cleanup can delete exactly that user.
   */
  private async createUser(): Promise<StorageUserCredentials> {
    this.identityProvider = await StorageIdentityProvider.create(
      this.settings.idpURL,
      this.settings.idpUsername,
      this.settings.idpPassword,
      this.settings.ignoreHTTPSErrors,
    );
    // createTenant ran before this method, so the tenant exists; the
    // guard keeps that invariant compiler-checked instead of asserted.
    const tenant = this.tenant;
    if (!tenant) {
      throw new Error('Tenant ownership is unavailable; user provisioning refused.');
    }
    const username = `${this.name}-user`;
    const credentials = await this.identityProvider.createUser(
      tenant,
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
    logProgress(flow, `User "${username}" logged in; OSAC user captured.`);
    return credentials;
  }

  /**
   * Register the tenant's SSH public key as a secret so VM creation can
   * select it in the wizard. The key is throwaway; nothing private is kept.
   */
  private async createSshKey(): Promise<void> {
    // createUser ran before this method, so the tenant exists; the guard
    // keeps the invariant compiler-checked for the ownership check below.
    const tenant = this.tenant;
    if (!tenant) {
      throw new Error('Tenant ownership is unavailable; secret provisioning refused.');
    }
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
      this.secret.tenant !== tenant.id ||
      this.secret.project !== ''
    ) {
      throw new Error('Created SSH secret ownership could not be verified.');
    }
    this.secretPending = false;
    await this.record();
  }

  /**
   * Capture the OSAC user that the first login created just-in-time. The
   * record must match the Keycloak identity exactly; more than one match, or
   * a user linked to a different identity, refuses cleanup rather than
   * deleting the wrong account.
   */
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

  /**
   * Provision the tenant, the user, and the SSH secret, and log the user in
   * on the test's page. Returns the user's credentials for the caller.
   */
  async setup(): Promise<StorageUserCredentials> {
    await this.record(true);
    await this.createTenant();
    const credentials = await this.createUser();
    await this.createSshKey();
    return credentials;
  }

  /**
   * Delete everything this fixture owns, newest first: the secret, then the
   * OSAC user, then the Keycloak user, then the tenant. Called only after all
   * fixture-owned VMs are verified absent, and only when no creation outcome
   * is uncertain — an uncertain state keeps the tenant for manual recovery.
   */
  async cleanup(): Promise<void> {
    try {
      if (this.tenantPending || this.secretPending) {
        throw new Error('A resource creation outcome is uncertain; tenant cleanup refused.');
      }
      if (!this.tenant) {
        return;
      }
      await this.cleanupSecret();
      await this.cleanupUser();
      await this.verifyTenant();
      if (!this.adminPage) {
        throw new Error('Provider session is unavailable; cleanup refused.');
      }
      logProgress(flow, `Deleting tenant "${this.name}".`);
      await connectPost(this.adminPage, `${privateTenants}/Delete`, { id: this.tenant.id });
      await waitForVerifiedAbsence(
        this.adminPage,
        `${privateTenants}/Get`,
        this.tenant.id,
        'Tenant',
        cleanupTimeout,
      );
      this.tenantDeleted = true;
      await this.record();
    } finally {
      await this.dispose();
    }
  }

  private async cleanupSecret(): Promise<void> {
    await this.verifyTenant();
    if (!this.secret) {
      return;
    }
    // The secret must still be exactly the one this run created; a changed
    // owner or project means the journal no longer describes reality.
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
    await waitForVerifiedAbsence(
      this.userPage,
      `${publicSecrets}/Get`,
      secretId,
      'SSH secret',
      cleanupTimeout,
    );
  }

  private async cleanupUser(): Promise<void> {
    if (!this.user) {
      return;
    }
    if (!this.identityProvider) {
      throw new Error('Identity-provider access is unavailable; cleanup refused.');
    }
    const recordUser = async (user: OwnedStorageUser) => {
      this.user = { ...user };
      await this.record();
    };
    if (!this.userLoginStarted) {
      // Never logged in: no OSAC user exists, only the Keycloak identity.
      await this.identityProvider.deleteUser(this.user, () => this.verifyTenant(), recordUser);
      return;
    }
    if (!this.osacUser) {
      await this.captureOsacUser();
    }
    const owned = this.osacUser;
    if (!owned || !this.adminPage) {
      throw new Error('OSAC user ownership is unavailable.');
    }
    await this.identityProvider.verifyUser(this.user, () => this.verifyTenant());
    // The OSAC user record must be unchanged since capture; only then may
    // cleanup delete exactly that user, in exactly that order (OSAC first,
    // Keycloak second).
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
    await connectPost(this.adminPage, `${privateUsers}/Delete`, { id: owned.id });
    await waitForVerifiedAbsence(
      this.adminPage,
      `${privateUsers}/Get`,
      owned.id,
      'OSAC user',
      cleanupTimeout,
    );
    await this.identityProvider.waitForUserDeletion(this.user, recordUser);
  }

  /** Release the browser contexts and the identity-provider session. */
  async dispose(): Promise<void> {
    await this.identityProvider?.dispose();
    await this.adminContext?.close();
  }
}
