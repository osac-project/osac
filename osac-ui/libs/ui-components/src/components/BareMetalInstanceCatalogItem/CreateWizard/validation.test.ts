import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { Architecture } from '@osac/types';

import { buildBareMetalCatalogStepSchema } from './validation';

const t = ((key: string, options?: Record<string, unknown>) => {
  if (!options) {
    return key;
  }
  return key.replace(/\{\{(\w+)\}\}/g, (_, name: string) => {
    const value = options[name];
    return typeof value === 'string' || typeof value === 'number' ? String(value) : '';
  });
}) as TFunction;

describe('buildBareMetalCatalogStepSchema', () => {
  it('rejects whitespace-only user data when locked', async () => {
    const schema = buildBareMetalCatalogStepSchema('configuration', t, 'tenant-admin');

    await expect(
      schema?.validate({
        instanceType: { locked: false, value: { id: '', name: '' } },
        diskImage: { locked: false, value: { id: '', name: '' } },
        userData: { locked: true, value: '  ' },
      }),
    ).rejects.toMatchObject({
      path: 'userData.value',
      message: 'User data is required when locked',
    });
  });

  it('allows a locked Secret user-data source without inline text', async () => {
    const schema = buildBareMetalCatalogStepSchema('configuration', t, 'tenant-admin');

    await expect(
      schema?.validate({
        instanceType: { locked: false, value: { id: '', name: '' } },
        diskImage: { locked: false, value: { id: '', name: '' } },
        userData: { locked: true, value: '' },
        userDataSecret: { value: 'cloud-init' },
      }),
    ).resolves.toBeDefined();
  });

  it('rejects when type and disk image are selected but architecture fields are not hydrated', async () => {
    const schema = buildBareMetalCatalogStepSchema('configuration', t, 'tenant-admin');

    await expect(
      schema?.validate({
        instanceType: { locked: false, value: { id: 'type-1', name: 'amd64-type' } },
        diskImage: { locked: false, value: { id: 'image-1', name: 'fedora' } },
        userData: { locked: false, value: '' },
        instanceTypeArchitecture: '',
        diskImageArchitectures: [],
      }),
    ).rejects.toMatchObject({
      path: 'diskImage.value',
      message:
        'Instance type and disk image details are still loading. Wait a moment and try again.',
    });
  });

  it('rejects a mismatched type and disk image when both are resolved', async () => {
    const schema = buildBareMetalCatalogStepSchema('configuration', t, 'tenant-admin');

    await expect(
      schema?.validate({
        instanceType: { locked: false, value: { id: 'type-1', name: 'amd64-type' } },
        diskImage: { locked: false, value: { id: 'image-1', name: 'arm-image' } },
        userData: { locked: false, value: '' },
        instanceTypeArchitecture: 'amd64',
        diskImageArchitectures: [Architecture.ARM64],
      }),
    ).rejects.toMatchObject({
      path: 'diskImage.value',
      message:
        'Disk image supports arm64, instance type uses amd64. Select a compatible disk image.',
    });
  });

  it('rejects user data larger than 64 KB', async () => {
    const schema = buildBareMetalCatalogStepSchema('configuration', t, 'tenant-admin');

    await expect(
      schema?.validate({
        userData: { locked: false, value: 'x'.repeat(65537) },
      }),
    ).rejects.toMatchObject({
      path: 'userData.value',
      message: 'User data must not exceed 64 KB.',
    });
  });
});
