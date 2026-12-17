import { expect, test } from '@playwright/test';

import { parseResourceIdentity } from '../../../libs/test-utils/src/resource_identity';

const metadata = {
  name: 'run-owned',
  tenant: 'tenant-owned',
  project: 'project-owned',
  creationTimestamp: '2026-01-01T00:00:00Z',
};
const object = { id: 'resource-owned', metadata };
const invalidIdentityMessage = 'Resource ownership could not be verified.';

test('retains only ownership fields, never Secret data', () => {
  expect(
    parseResourceIdentity(
      { ...object, type: 'SECRET_TYPE_SSH_PUBLIC_KEY', data: { public_key: 'not-retained' } },
      invalidIdentityMessage,
    ),
  ).toEqual({ id: object.id, ...metadata });
});

test('normalizes an omitted default-project ID to an empty string', () => {
  expect(
    parseResourceIdentity(
      {
        ...object,
        metadata: {
          name: metadata.name,
          tenant: metadata.tenant,
          creationTimestamp: metadata.creationTimestamp,
        },
      },
      invalidIdentityMessage,
    ),
  ).toEqual({ id: object.id, ...metadata, project: '' });
});

for (const [name, value] of [
  ['missing resource', undefined],
  ['null resource', null],
  ['missing metadata', { id: object.id }],
  ['empty ID', { ...object, id: '' }],
  ['non-string ID', { ...object, id: 42 }],
  ['empty name', { ...object, metadata: { ...metadata, name: '' } }],
  ['missing tenant', { ...object, metadata: { ...metadata, tenant: undefined } }],
  ['empty tenant', { ...object, metadata: { ...metadata, tenant: '' } }],
  ['non-string project', { ...object, metadata: { ...metadata, project: null } }],
  ['missing timestamp', { ...object, metadata: { ...metadata, creationTimestamp: undefined } }],
  ['invalid timestamp', { ...object, metadata: { ...metadata, creationTimestamp: 'invalid' } }],
] as const) {
  test(`rejects ${name} with the caller's safe error message`, () => {
    expect(() => parseResourceIdentity(value, invalidIdentityMessage)).toThrow(
      new Error(invalidIdentityMessage),
    );
  });
}
