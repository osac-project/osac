import React, { type ReactNode, createElement } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { Architecture, DiskImageLifecycle, DiskImages, GuestOSFamily } from '@osac/types';

import {
  DISK_IMAGE_NON_OBSOLETE_FILTER,
  buildDiskImageListFilter,
  diskImageListRequestFilter,
} from './disk-image';
import { ApiProvider } from '../../api/api-context';
import { useListResource } from '../../api/use-resource';
import { createMockConnectTransport } from '../../test-utils/createMockConnectTransport';
import {
  type DiskImageListFilterableItem,
  diskImageMatchesListFilter,
} from '../../test-utils/disk-image-list-filter';

const makeWrapper = (transport: ReturnType<typeof createMockConnectTransport>) => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      ApiProvider,
      { transport } as React.ComponentProps<typeof ApiProvider>,
      createElement(QueryClientProvider, { client: queryClient }, children),
    );
  return { wrapper, queryClient };
};

describe('DISK_IMAGE_NON_OBSOLETE_FILTER', () => {
  it('excludes OBSOLETE via a single-enum != comparison', () => {
    expect(DISK_IMAGE_NON_OBSOLETE_FILTER).toBe(
      `this.spec.lifecycle != ${DiskImageLifecycle.OBSOLETE}`,
    );
  });
});

describe('buildDiskImageListFilter', () => {
  it.each([
    ['no criteria', {}, undefined],
    ['search only', { search: 'fedora' }, 'this.metadata.name.contains("fedora")'],
    [
      'search escapes quotes and backslashes to stay inside the CEL string literal',
      { search: 'a"b\\c' },
      'this.metadata.name.contains("a\\"b\\\\c")',
    ],
    [
      'guestOsFamily only',
      { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
      `this.spec.guest_os_family == ${GuestOSFamily.GUEST_OS_FAMILY_LINUX}`,
    ],
    [
      'single architecture value',
      { architecture: [Architecture.AMD64] },
      `(${Architecture.AMD64} in this.spec.architecture)`,
    ],
    [
      'multiple architecture values',
      { architecture: [Architecture.AMD64, Architecture.ARM64] },
      `(${Architecture.AMD64} in this.spec.architecture || ${Architecture.ARM64} in this.spec.architecture)`,
    ],
    [
      'multiple architecture values keep their grouping next to other criteria',
      { search: 'fedora', architecture: [Architecture.AMD64, Architecture.ARM64] },
      `this.metadata.name.contains("fedora") && (${Architecture.AMD64} in this.spec.architecture || ${Architecture.ARM64} in this.spec.architecture)`,
    ],
    ['scope global', { scope: 'global' as const }, 'this.metadata.tenant == "shared"'],
    ['scope tenant', { scope: 'tenant' as const }, 'this.metadata.tenant != "shared"'],
    [
      'single lifecycle value, no show-obsolete',
      { lifecycle: [DiskImageLifecycle.AVAILABLE] },
      `this.spec.lifecycle == ${DiskImageLifecycle.AVAILABLE}`,
    ],
    [
      'multiple lifecycle values, no show-obsolete',
      { lifecycle: [DiskImageLifecycle.AVAILABLE, DiskImageLifecycle.DEPRECATED] },
      `(this.spec.lifecycle == ${DiskImageLifecycle.AVAILABLE} || this.spec.lifecycle == ${DiskImageLifecycle.DEPRECATED})`,
    ],
    [
      'show-obsolete with an explicit lifecycle selection unions in OBSOLETE',
      { lifecycle: [DiskImageLifecycle.AVAILABLE], showObsolete: true },
      `(this.spec.lifecycle == ${DiskImageLifecycle.AVAILABLE} || this.spec.lifecycle == ${DiskImageLifecycle.OBSOLETE})`,
    ],
    [
      'show-obsolete with no lifecycle selection widens to every state',
      { showObsolete: true },
      `(this.spec.lifecycle == ${DiskImageLifecycle.UNSPECIFIED} || this.spec.lifecycle == ${DiskImageLifecycle.AVAILABLE} || this.spec.lifecycle == ${DiskImageLifecycle.DEPRECATED} || this.spec.lifecycle == ${DiskImageLifecycle.OBSOLETE})`,
    ],
    [
      'multiple dimensions combine with &&',
      {
        search: 'fedora',
        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
        scope: 'global' as const,
      },
      `this.metadata.name.contains("fedora") && this.spec.guest_os_family == ${GuestOSFamily.GUEST_OS_FAMILY_LINUX} && this.metadata.tenant == "shared"`,
    ],
  ])('%s', (_name, criteria, expected) => {
    expect(buildDiskImageListFilter(criteria)).toBe(expected);
  });

  it('keeps default obsolete exclusion when search text resembles a lifecycle predicate', () => {
    const composedFilter = diskImageListRequestFilter({ search: 'this.spec.lifecycle ==' });
    expect(composedFilter).toContain(DISK_IMAGE_NON_OBSOLETE_FILTER);
    expect(composedFilter).toContain('this.metadata.name.contains("this.spec.lifecycle ==")');
  });

  it('is not double-excluded by the default lifecycle filter when passed through useListResource', async () => {
    let capturedFilter: string | undefined;
    const transport = createMockConnectTransport(
      {},
      {
        onDiskImageList: (req) => {
          capturedFilter = req.filter;
          return { items: [] };
        },
      },
    );
    const composedFilter = diskImageListRequestFilter({ showObsolete: true });
    const { wrapper } = makeWrapper(transport);
    const { result } = renderHook(() => useListResource(DiskImages, { filter: composedFilter }), {
      wrapper,
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(capturedFilter).toBe(composedFilter);
    expect(capturedFilter).not.toContain(DISK_IMAGE_NON_OBSOLETE_FILTER);
  });
});

describe('diskImageMatchesListFilter', () => {
  const item: DiskImageListFilterableItem = {
    metadata: { name: 'fedora-41', tenant: 'shared' },
    spec: {
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.AMD64, Architecture.ARM64],
      lifecycle: DiskImageLifecycle.AVAILABLE,
    },
  };

  it('matches when filter is undefined', () => {
    expect(diskImageMatchesListFilter(item, undefined)).toBe(true);
  });

  it('matches search terms against name', () => {
    expect(diskImageMatchesListFilter(item, buildDiskImageListFilter({ search: 'fedora' }))).toBe(
      true,
    );
    expect(diskImageMatchesListFilter(item, buildDiskImageListFilter({ search: 'missing' }))).toBe(
      false,
    );
  });

  it('matches guest OS family and architecture clauses', () => {
    expect(
      diskImageMatchesListFilter(
        item,
        buildDiskImageListFilter({ guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX }),
      ),
    ).toBe(true);
    expect(
      diskImageMatchesListFilter(
        item,
        buildDiskImageListFilter({ guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS }),
      ),
    ).toBe(false);
    expect(
      diskImageMatchesListFilter(
        item,
        buildDiskImageListFilter({ architecture: [Architecture.S390X] }),
      ),
    ).toBe(false);
    expect(
      diskImageMatchesListFilter(
        item,
        buildDiskImageListFilter({ architecture: [Architecture.ARM64] }),
      ),
    ).toBe(true);
  });

  it('matches scope clauses', () => {
    expect(diskImageMatchesListFilter(item, buildDiskImageListFilter({ scope: 'global' }))).toBe(
      true,
    );
    expect(diskImageMatchesListFilter(item, buildDiskImageListFilter({ scope: 'tenant' }))).toBe(
      false,
    );
    const tenantItem = { ...item, metadata: { ...item.metadata, tenant: 'tenant-1' } };
    expect(
      diskImageMatchesListFilter(tenantItem, buildDiskImageListFilter({ scope: 'tenant' })),
    ).toBe(true);
  });

  it('matches predicate-shaped search text literally without imposing filters', () => {
    const lifecycleItem: DiskImageListFilterableItem = {
      metadata: { name: 'this.spec.lifecycle == 999', tenant: 'shared' },
      spec: { lifecycle: DiskImageLifecycle.AVAILABLE },
    };
    expect(
      diskImageMatchesListFilter(
        lifecycleItem,
        diskImageListRequestFilter({ search: 'this.spec.lifecycle == 999' }),
      ),
    ).toBe(true);

    const guestOsItem: DiskImageListFilterableItem = {
      metadata: { name: 'this.spec.guest_os_family == 999', tenant: 'shared' },
      spec: {
        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
        lifecycle: DiskImageLifecycle.AVAILABLE,
      },
    };
    expect(
      diskImageMatchesListFilter(
        guestOsItem,
        diskImageListRequestFilter({ search: 'this.spec.guest_os_family == 999' }),
      ),
    ).toBe(true);

    const architectureItem: DiskImageListFilterableItem = {
      metadata: { name: '999 in this.spec.architecture', tenant: 'shared' },
      spec: { architecture: [Architecture.AMD64], lifecycle: DiskImageLifecycle.AVAILABLE },
    };
    expect(
      diskImageMatchesListFilter(
        architectureItem,
        diskImageListRequestFilter({ search: '999 in this.spec.architecture' }),
      ),
    ).toBe(true);

    const scopeItem: DiskImageListFilterableItem = {
      metadata: { name: 'this.metadata.tenant == "shared"', tenant: 'shared' },
      spec: { lifecycle: DiskImageLifecycle.AVAILABLE },
    };
    expect(
      diskImageMatchesListFilter(
        scopeItem,
        diskImageListRequestFilter({ search: 'this.metadata.tenant == "shared"' }),
      ),
    ).toBe(true);

    expect(
      diskImageMatchesListFilter(
        item,
        diskImageListRequestFilter({ search: 'this.spec.lifecycle == 999' }),
      ),
    ).toBe(false);
  });

  it('applies the default obsolete exclusion', () => {
    expect(diskImageMatchesListFilter(item, diskImageListRequestFilter({}))).toBe(true);
    const obsoleteItem = {
      ...item,
      spec: { ...item.spec, lifecycle: DiskImageLifecycle.OBSOLETE },
    };
    expect(diskImageMatchesListFilter(obsoleteItem, diskImageListRequestFilter({}))).toBe(false);
    expect(
      diskImageMatchesListFilter(obsoleteItem, diskImageListRequestFilter({ showObsolete: true })),
    ).toBe(true);
  });

  it('matches lifecycle selections', () => {
    const deprecatedItem = {
      ...item,
      spec: { ...item.spec, lifecycle: DiskImageLifecycle.DEPRECATED },
    };
    expect(
      diskImageMatchesListFilter(
        deprecatedItem,
        diskImageListRequestFilter({ lifecycle: [DiskImageLifecycle.DEPRECATED] }),
      ),
    ).toBe(true);
    expect(
      diskImageMatchesListFilter(
        item,
        diskImageListRequestFilter({ lifecycle: [DiskImageLifecycle.DEPRECATED] }),
      ),
    ).toBe(false);
  });
});
