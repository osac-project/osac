import { type APIRequestContext, type APIResponse, expect, test } from '@playwright/test';

import {
  type OwnedStorageUser,
  StorageIdentityProvider,
} from '../src/vmaas/storage/storage_identity';

const userId = '12345678-1234-1234-1234-123456789abc';
const tenant = { id: 'storage-tenant', creationTimestamp: '2026-01-01T00:00:00Z' };

const response = (status: number, body: unknown = {}, headers: Record<string, string> = {}) =>
  ({
    status: () => status,
    json: () => Promise.resolve(body),
    headers: () => headers,
    url: () => 'https://keycloak.test/admin/realms/osac/users',
    dispose: async () => {},
  }) as unknown as APIResponse;

const fixture = (conflict = false) => {
  const requests: string[] = [];
  let exists = false;
  let createdTimestamp = 1234;
  const context = {
    post: () => Promise.resolve(response(200, { access_token: 'test-token' })),
    fetch: (path: string, options: { method: string }) => {
      requests.push(`${options.method} ${path}`);
      if (path.includes('/organizations?')) {
        return Promise.resolve(response(200, [{ id: 'org-id', name: tenant.id }]));
      }
      if (path.endsWith('/users') && options.method === 'POST') {
        if (conflict) {
          return Promise.resolve(response(409));
        }
        exists = true;
        return Promise.resolve(
          response(
            201,
            {},
            { location: `https://keycloak.test/admin/realms/osac/users/${userId}` },
          ),
        );
      }
      if (path.endsWith(`/users/${userId}`) && options.method === 'GET') {
        return Promise.resolve(
          exists
            ? response(200, { id: userId, username: 'regular-user', createdTimestamp })
            : response(404, { error: 'User not found' }),
        );
      }
      if (path.endsWith(`/users/${userId}`) && options.method === 'DELETE') {
        exists = false;
        return Promise.resolve(response(204));
      }
      if (path.endsWith('/reset-password') || path.endsWith('/members')) {
        return Promise.resolve(response(204));
      }
      if (path.endsWith('/groups') && options.method === 'POST') {
        return Promise.resolve(response(201, { id: 'group-id', name: '/members' }));
      }
      if (path.endsWith('/groups') && options.method === 'GET') {
        return Promise.resolve(response(200, [{ id: 'group-id', name: '/members' }]));
      }
      if (path.includes('/groups/') && path.endsWith(`/members/${userId}`)) {
        return Promise.resolve(response(204));
      }
      throw new Error(`Unexpected identity request: ${options.method} ${path}`);
    },
  };
  const Constructor = StorageIdentityProvider as unknown as new (
    client: APIRequestContext,
    username: string,
    password: string,
  ) => StorageIdentityProvider;
  const provider = new Constructor(context as unknown as APIRequestContext, 'admin', 'test');
  return { provider, requests, changeIdentity: () => (createdTimestamp = 4321) };
};

test('journals an acknowledged identity and deletes only that identity', async () => {
  const { provider, requests } = fixture();
  const records: OwnedStorageUser[] = [];
  const save = (user: OwnedStorageUser) => {
    records.push({ ...user });
    return Promise.resolve();
  };
  await provider.createUser(tenant, 'regular-user', async () => {}, save);
  expect(records.map(({ state }) => state)).toEqual(['create-pending', 'created', 'created']);
  expect(records[2]).toMatchObject({ id: userId, createdTimestamp: 1234 });
  await provider.deleteUser(records[2], async () => {}, save);
  expect(records.at(-1)?.state).toBe('deleted');
  expect(requests.filter((request) => request.startsWith('DELETE '))).toEqual([
    `DELETE /admin/realms/osac/users/${userId}`,
  ]);
  expect(requests).toContain(
    `PUT /admin/realms/osac/organizations/org-id/groups/group-id/members/${userId}`,
  );
});

test('refuses cleanup when a recorded user no longer matches', async () => {
  const { provider, requests, changeIdentity } = fixture();
  let owned: OwnedStorageUser | undefined;
  const save = (user: OwnedStorageUser) => {
    owned = { ...user };
    return Promise.resolve();
  };
  await provider.createUser(tenant, 'regular-user', async () => {}, save);
  if (!owned) {
    throw new Error('User identity was not recorded.');
  }
  changeIdentity();
  await expect(provider.deleteUser(owned, async () => {}, save)).rejects.toThrow(
    'User identity did not match the run record; cleanup refused.',
  );
  expect(requests.some((request) => request.startsWith('DELETE '))).toBe(false);
});

test('does not adopt an existing username when creation conflicts', async () => {
  const { provider, requests } = fixture(true);
  const records: OwnedStorageUser[] = [];
  await expect(
    provider.createUser(
      tenant,
      'regular-user',
      async () => {},
      (user) => {
        records.push({ ...user });
        return Promise.resolve();
      },
    ),
  ).rejects.toThrow('Identity-provider user creation returned HTTP 409.');
  expect(records.map(({ state }) => state)).toEqual(['create-pending']);
  expect(requests.some((request) => request.startsWith('DELETE '))).toBe(false);
});
