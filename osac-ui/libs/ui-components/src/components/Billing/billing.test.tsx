import React, { type ReactNode, createElement } from 'react';
import { create } from '@bufbuild/protobuf';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatusSchema,
  BillingProviderStatuses,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
} from '@osac/types/private';

import { useCreateTenantBillingAssignment, useUpdateTenantBillingAssignment } from './billing';
import { ApiProvider } from '../../api/api-context';
import { useGetResource, useListResource } from '../../api/use-resource';
import { createMockConnectTransport } from '../../test-utils/createMockConnectTransport';

const billingAccount = create(BillingAccountSchema, {
  id: 'billing-account-1',
  status: {
    providerKey: 'm360',
    displayName: 'Development account',
    baseCurrency: 'USD',
    state: BillingAccountState.ACTIVE,
  },
});

const providerStatus = create(BillingProviderStatusSchema, {
  state: BillingProviderState.AVAILABLE,
  providerKey: 'm360',
});

const assignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-1',
  metadata: { name: 'tenant-account', tenant: 'tenant-1' },
  spec: { billingAccount: { id: billingAccount.id } },
});

const makeWrapper = (transport: ReturnType<typeof createMockConnectTransport>) => {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false, refetchInterval: false },
      mutations: { retry: false },
    },
  });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      ApiProvider,
      { transport } as React.ComponentProps<typeof ApiProvider>,
      createElement(QueryClientProvider, { client: queryClient }, children),
    );
  return { wrapper };
};

describe('billing API hooks', () => {
  it('makes no account or assignment requests when their queries are disabled', () => {
    const calls = { accounts: 0, assignments: 0 };
    const transport = createMockConnectTransport(
      {},
      {
        onBillingAccountsList: () => {
          calls.accounts += 1;
          return { items: [] };
        },
        onTenantBillingAssignmentsList: () => {
          calls.assignments += 1;
          return { items: [] };
        },
      },
    );
    const { wrapper } = makeWrapper(transport);

    const accounts = renderHook(() => useListResource(BillingAccounts, {}, { enabled: false }), {
      wrapper,
    });
    const assignments = renderHook(
      () => useListResource(TenantBillingAssignments, {}, { enabled: false }),
      { wrapper },
    );

    expect(accounts.result.current.fetchStatus).toBe('idle');
    expect(assignments.result.current.fetchStatus).toBe('idle');
    expect(calls).toEqual({ accounts: 0, assignments: 0 });
  });

  it('reads provider status, accounts, and assignments through resource hooks', async () => {
    const calls = { status: 0, accounts: 0, assignments: 0 };
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => {
          calls.status += 1;
          return { object: providerStatus };
        },
        onBillingAccountsList: () => {
          calls.accounts += 1;
          return { items: [billingAccount] };
        },
        onTenantBillingAssignmentsList: () => {
          calls.assignments += 1;
          return { items: [assignment] };
        },
      },
    );
    const { wrapper } = makeWrapper(transport);

    const status = renderHook(() => useGetResource(BillingProviderStatuses, {}), { wrapper });
    const accounts = renderHook(() => useListResource(BillingAccounts), { wrapper });
    const assignments = renderHook(() => useListResource(TenantBillingAssignments), { wrapper });

    await waitFor(() => expect(status.result.current.data?.object).toEqual(providerStatus));
    await waitFor(() => expect(accounts.result.current.data?.items).toEqual([billingAccount]));
    await waitFor(() => expect(assignments.result.current.data?.items).toEqual([assignment]));
    expect(calls).toEqual({ status: 1, accounts: 1, assignments: 1 });
  });

  it('sends the supported update mask and refreshes billing lists after assignment writes', async () => {
    const calls = { accounts: 0, assignments: 0 };
    let updateMaskPaths: string[] | undefined;
    const transport = createMockConnectTransport(
      {},
      {
        onBillingAccountsList: () => {
          calls.accounts += 1;
          return { items: [billingAccount] };
        },
        onTenantBillingAssignmentsList: () => {
          calls.assignments += 1;
          return { items: [assignment] };
        },
        onTenantBillingAssignmentCreate: (request) => ({ object: request.object }),
        onTenantBillingAssignmentUpdate: (request) => {
          updateMaskPaths = request.updateMask?.paths;
          return { object: request.object };
        },
      },
    );
    const { wrapper } = makeWrapper(transport);

    const hooks = renderHook(
      () => ({
        accounts: useListResource(BillingAccounts),
        assignments: useListResource(TenantBillingAssignments),
        create: useCreateTenantBillingAssignment(),
        update: useUpdateTenantBillingAssignment(),
      }),
      { wrapper },
    );
    await waitFor(() =>
      expect(hooks.result.current.accounts.data?.items).toEqual([billingAccount]),
    );
    await waitFor(() => expect(hooks.result.current.assignments.data?.items).toEqual([assignment]));

    let created;
    await act(async () => {
      created = await hooks.result.current.create.mutateAsync(assignment);
    });
    expect(created).toMatchObject({ object: { id: 'assignment-1' } });
    await waitFor(() => expect(calls).toEqual({ accounts: 2, assignments: 2 }));

    let updated;
    await act(async () => {
      updated = await hooks.result.current.update.mutateAsync({
        id: assignment.id,
        spec: { billingAccount: { id: billingAccount.id } },
      });
    });
    expect(updated).toMatchObject({ object: { id: 'assignment-1' } });
    expect(updateMaskPaths).toEqual(['spec.billing_account.id']);
    await waitFor(() => expect(calls).toEqual({ accounts: 3, assignments: 3 }));
  });
});
