/**
 * Keycloak identity provisioning for the storage suite's tenant users.
 *
 * OSAC's Users API does not create Keycloak accounts: it writes the OSAC
 * record only, and the user reconciler links an account that already exists.
 * A regular tenant member therefore has to be made the way OSAC makes its own
 * users — a Keycloak user in the osac realm with a password, added as a
 * member of the Keycloak organization named after the tenant. Logging in once
 * then creates the OSAC user record just in time, as for any tenant member.
 *
 * Every operation goes through the master-realm admin-cli credentials (see
 * storage_env.ts for where they come from) and verifies the run-owned tenant
 * before acting, so this class can never touch another run's identities.
 */

import { type APIRequestContext, type APIResponse, expect, request } from '@playwright/test';
import { randomBytes } from 'node:crypto';

import type { TenantIdentity } from '../../../../../libs/test-utils/src/tenants.page';

const requestTimeout = 30_000;
const identityTimeout = 120_000;

/** The journal record for the tenant user this run created, and its state. */
export interface OwnedStorageUser {
  tenant: TenantIdentity;
  username: string;
  id?: string;
  createdTimestamp?: number;
  state: 'create-pending' | 'created' | 'deleted';
}

/** The login of the run-owned tenant user; the password is never journaled. */
export interface StorageUserCredentials {
  username: string;
  password: string;
}

interface KeycloakUser {
  id?: string;
  username?: string;
  createdTimestamp?: number;
}

interface KeycloakNamedObject {
  id?: string;
  name?: string;
}

/** Identity-provider operations for users belonging to a verified run-owned tenant. */
export class StorageIdentityProvider {
  private constructor(
    private readonly client: APIRequestContext,
    private readonly adminUsername: string,
    private readonly adminPassword: string,
  ) {}

  static async create(
    baseURL: string,
    username: string,
    password: string,
    ignoreHTTPSErrors: boolean,
  ): Promise<StorageIdentityProvider> {
    let url: URL;
    try {
      url = new URL(baseURL);
    } catch {
      throw new Error('The identity-provider URL must be an HTTPS origin without credentials.');
    }
    if (
      url.protocol !== 'https:' ||
      url.username ||
      url.password ||
      url.pathname !== '/' ||
      url.search ||
      url.hash
    ) {
      throw new Error('The identity-provider URL must be an HTTPS origin without credentials.');
    }
    const client = await request.newContext({
      baseURL: url.origin,
      ignoreHTTPSErrors,
      timeout: requestTimeout,
      maxRedirects: 0,
    });
    return new StorageIdentityProvider(client, username, password);
  }

  async dispose(): Promise<void> {
    await this.client.dispose();
  }

  private async token(): Promise<string> {
    let response: APIResponse;
    try {
      response = await this.client.post('/realms/master/protocol/openid-connect/token', {
        form: {
          grant_type: 'password',
          client_id: 'admin-cli',
          username: this.adminUsername,
          password: this.adminPassword,
        },
      });
    } catch {
      throw new Error('Identity-provider administrator authentication failed.');
    }
    try {
      if (response.status() !== 200) {
        throw new Error(
          `Identity-provider administrator authentication returned HTTP ${response.status()}.`,
        );
      }
      let result: { access_token?: unknown };
      try {
        result = (await response.json()) as { access_token?: unknown };
      } catch {
        throw new Error('Identity-provider authentication returned an invalid response.');
      }
      if (typeof result.access_token !== 'string' || !result.access_token) {
        throw new Error('Identity-provider authentication did not return a token.');
      }
      return result.access_token;
    } finally {
      await response.dispose();
    }
  }

  private async call(
    method: 'GET' | 'POST' | 'PUT' | 'DELETE',
    path: string,
    data?: unknown,
  ): Promise<APIResponse> {
    const token = await this.token();
    try {
      return await this.client.fetch(`/admin/realms/osac${path}`, {
        method,
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        ...(data === undefined ? {} : { data }),
      });
    } catch {
      throw new Error(`Identity-provider ${method} request failed.`);
    }
  }

  private async namedObjects(path: string): Promise<KeycloakNamedObject[]> {
    const response = await this.call('GET', path);
    try {
      if (response.status() !== 200) {
        throw new Error(`Identity-provider lookup returned HTTP ${response.status()}.`);
      }
      const result: unknown = await response.json();
      if (!Array.isArray(result)) {
        throw new Error('Identity-provider lookup returned an invalid list.');
      }
      return result as KeycloakNamedObject[];
    } finally {
      await response.dispose();
    }
  }

  private async organizationId(tenantName: string): Promise<string> {
    let id = '';
    await expect
      .poll(
        async () => {
          const query = new URLSearchParams({ exact: 'true', search: tenantName });
          const matching = (await this.namedObjects(`/organizations?${query}`)).filter(
            (organization) => organization.name === tenantName && organization.id,
          );
          if (matching.length > 1) {
            throw new Error('More than one matching tenant organization was found.');
          }
          id = matching[0]?.id ?? '';
          return Boolean(id);
        },
        { timeout: identityTimeout, intervals: [1_000, 2_000, 5_000] },
      )
      .toBe(true);
    return id;
  }

  private async requireStatus(response: APIResponse, statuses: number[]): Promise<void> {
    try {
      if (!statuses.includes(response.status())) {
        throw new Error(`Identity-provider operation returned HTTP ${response.status()}.`);
      }
    } finally {
      await response.dispose();
    }
  }

  /** Provision a non-admin login; journal IDs before any subsequent mutation. */
  async createUser(
    tenant: TenantIdentity,
    username: string,
    verifyTenant: () => Promise<void>,
    record: (user: OwnedStorageUser) => Promise<void>,
  ): Promise<StorageUserCredentials> {
    await verifyTenant();
    const organizationId = await this.organizationId(tenant.id);
    const password = `Aa1!${randomBytes(24).toString('base64url')}`;
    const owned: OwnedStorageUser = { tenant, username, state: 'create-pending' };
    await record(owned);
    const response = await this.call('POST', '/users', {
      username,
      enabled: true,
      email: `${username}@e2e.osac.test`,
      emailVerified: true,
      firstName: 'E2E',
      lastName: username,
    });
    try {
      if (response.status() !== 201) {
        throw new Error(`Identity-provider user creation returned HTTP ${response.status()}.`);
      }
      const location = response.headers().location;
      const id = location ? new URL(location, response.url()).pathname.split('/').pop() : undefined;
      if (!id || !/^[a-f0-9-]{36}$/i.test(id)) {
        throw new Error('Identity-provider user creation did not return an identifiable user.');
      }
      owned.id = id;
      owned.state = 'created';
      await record(owned);
    } finally {
      await response.dispose();
    }

    const id = owned.id;
    if (!id) {
      throw new Error('Created user ID is unavailable.');
    }
    const userResponse = await this.call('GET', `/users/${encodeURIComponent(id)}`);
    try {
      if (userResponse.status() !== 200) {
        throw new Error(`Identity-provider user lookup returned HTTP ${userResponse.status()}.`);
      }
      const user = (await userResponse.json()) as KeycloakUser;
      if (user.id !== id || user.username !== username || !Number.isFinite(user.createdTimestamp)) {
        throw new Error('Created user identity could not be verified.');
      }
      owned.createdTimestamp = user.createdTimestamp;
      await record(owned);
    } finally {
      await userResponse.dispose();
    }

    await verifyTenant();
    await this.requireStatus(
      await this.call('PUT', `/users/${encodeURIComponent(id)}/reset-password`, {
        type: 'password',
        value: password,
        temporary: false,
      }),
      [204],
    );
    const organizationPath = `/organizations/${encodeURIComponent(organizationId)}`;
    await this.requireStatus(
      await this.call('POST', `${organizationPath}/members`, id),
      [201, 204],
    );

    // OSAC's organization mapper requires the /members group for the tenant
    // organization claim; mirror the fulfillment-service test helper setup.
    const groupResponse = await this.call('POST', `${organizationPath}/groups`, {
      name: '/members',
    });
    let groupId = '';
    try {
      if (groupResponse.status() === 201) {
        const group = (await groupResponse.json()) as { id?: string };
        groupId = group.id ?? '';
      } else {
        await groupResponse.dispose();
        const listResponse = await this.call('GET', `${organizationPath}/groups`);
        try {
          if (listResponse.status() !== 200) {
            throw new Error(
              `Identity-provider group lookup returned HTTP ${listResponse.status()}.`,
            );
          }
          const groups = (await listResponse.json()) as Array<{ id?: string; name?: string }>;
          groupId = groups.find((g) => g.name === '/members')?.id ?? '';
        } finally {
          await listResponse.dispose();
        }
      }
    } catch (groupError) {
      await groupResponse.dispose().catch(() => undefined);
      throw groupError;
    }
    if (!groupId) {
      throw new Error(`Could not find /members group in the identity-provider organization.`);
    }
    await this.requireStatus(
      await this.call(
        'PUT',
        `${organizationPath}/groups/${encodeURIComponent(groupId)}/members/${encodeURIComponent(id)}`,
      ),
      [201, 204],
    );

    return { username, password };
  }

  /** Verify the identity acknowledged by the successful Create response. */
  async verifyUser(user: OwnedStorageUser, verifyTenant: () => Promise<void>): Promise<void> {
    if (!user.id || !Number.isFinite(user.createdTimestamp)) {
      throw new Error('User ownership is incomplete; cleanup refused.');
    }
    await verifyTenant();
    const path = `/users/${encodeURIComponent(user.id)}`;
    const response = await this.call('GET', path);
    try {
      if (response.status() !== 200) {
        throw new Error(`Identity-provider user verification returned HTTP ${response.status()}.`);
      }
      const current = (await response.json()) as KeycloakUser;
      if (
        current.id !== user.id ||
        current.username !== user.username ||
        current.createdTimestamp !== user.createdTimestamp
      ) {
        throw new Error('User identity did not match the run record; cleanup refused.');
      }
    } finally {
      await response.dispose();
    }
  }

  /** Wait for the exact identity to disappear after an authorized deletion. */
  async waitForUserDeletion(
    user: OwnedStorageUser,
    record: (user: OwnedStorageUser) => Promise<void>,
  ): Promise<void> {
    if (!user.id) {
      throw new Error('User ownership is incomplete; cleanup refused.');
    }
    const path = `/users/${encodeURIComponent(user.id)}`;
    await expect
      .poll(
        async () => {
          const result = await this.call('GET', path);
          try {
            if (result.status() !== 200 && result.status() !== 404) {
              throw new Error(
                `Identity-provider user verification returned HTTP ${result.status()}.`,
              );
            }
            if (result.status() === 404) {
              const body: unknown = await result.json().catch(() => null);
              if (
                typeof body !== 'object' ||
                body === null ||
                !('error' in body) ||
                body.error !== 'User not found'
              ) {
                throw new Error('Identity-provider user absence could not be verified.');
              }
            }
            return result.status();
          } finally {
            await result.dispose();
          }
        },
        { timeout: identityTimeout, intervals: [1_000, 2_000, 5_000] },
      )
      .toBe(404);
    await record({ ...user, state: 'deleted' });
  }

  /** Delete only the exact user acknowledged and verified during this run. */
  async deleteUser(
    user: OwnedStorageUser,
    verifyTenant: () => Promise<void>,
    record: (user: OwnedStorageUser) => Promise<void>,
  ): Promise<void> {
    await this.verifyUser(user, verifyTenant);
    if (!user.id) {
      throw new Error('User ownership is incomplete; cleanup refused.');
    }
    await this.requireStatus(
      await this.call('DELETE', `/users/${encodeURIComponent(user.id)}`),
      [204],
    );
    await this.waitForUserDeletion(user, record);
  }
}
