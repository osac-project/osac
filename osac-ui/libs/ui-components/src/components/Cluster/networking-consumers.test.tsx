import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { Cluster, ComputeInstance } from '@osac/types';

import { findSecurityGroupConsumers, useSecurityGroupConsumers } from './networking-consumers';
import { TestProviders } from '../../test-utils/TestProviders';

const computeInstance = (overrides: Record<string, unknown> = {}): ComputeInstance =>
  ({
    id: 'vm-1',
    metadata: { name: 'web-1' },
    spec: { networkAttachments: [] },
    ...overrides,
  }) as unknown as ComputeInstance;

const cluster = (overrides: Record<string, unknown> = {}): Cluster =>
  ({
    id: 'c-1',
    metadata: { name: 'cluster-1' },
    spec: {},
    ...overrides,
  }) as unknown as Cluster;

describe('findSecurityGroupConsumers', () => {
  it('reports a virtual machine whose attachment selects the group', () => {
    const vm = computeInstance({
      spec: { networkAttachments: [{ securityGroups: [{ id: 'sg-1', name: 'sg' }] }] },
    });

    expect(findSecurityGroupConsumers([vm], [], 'sg-1')).toEqual([
      { id: 'vm-1', name: 'web-1', kind: 'virtual machine' },
    ]);
  });

  it('reports a cluster whose attachment selects the group', () => {
    const c = cluster({
      spec: { networkAttachment: { securityGroups: [{ id: 'sg-1', name: 'sg' }] } },
    });

    expect(findSecurityGroupConsumers([], [c], 'sg-1')).toEqual([
      { id: 'c-1', name: 'cluster-1', kind: 'cluster' },
    ]);
  });

  it('ignores workloads that select a different group', () => {
    const vm = computeInstance({
      spec: { networkAttachments: [{ securityGroups: [{ id: 'sg-2', name: 'other' }] }] },
    });
    const c = cluster({ spec: { networkAttachment: { securityGroups: [] } } });

    expect(findSecurityGroupConsumers([vm], [c], 'sg-1')).toEqual([]);
  });

  it('returns an empty list when nothing uses the group', () => {
    expect(findSecurityGroupConsumers([], [], 'sg-1')).toEqual([]);
  });
});

describe('useSecurityGroupConsumers', () => {
  it('loads consumers from the workload listings', async () => {
    const vm = computeInstance({
      spec: { networkAttachments: [{ securityGroups: [{ id: 'sg-1', name: 'sg' }] }] },
    });
    const c = cluster({
      spec: { networkAttachment: { securityGroups: [{ id: 'sg-1', name: 'sg' }] } },
    });

    const { result } = renderHook(() => useSecurityGroupConsumers('sg-1'), {
      wrapper: ({ children }) => (
        <TestProviders apiFixtures={{ computeInstances: [vm], clusters: [c] }}>
          {children}
        </TestProviders>
      ),
    });

    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current.consumers).toEqual([
      { id: 'vm-1', name: 'web-1', kind: 'virtual machine' },
      { id: 'c-1', name: 'cluster-1', kind: 'cluster' },
    ]);
  });
});
