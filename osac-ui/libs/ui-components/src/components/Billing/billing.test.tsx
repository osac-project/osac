import React, { type ReactNode, createElement } from 'react';
import { create } from '@bufbuild/protobuf';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  BillingProviderStatusSchema,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import {
  useBillingAccounts,
  useBillingProviderStatus,
  useCreateTenantBillingAssignment,
  useTenantBillingAssignments,
  useUpdateTenantBillingAssignment,
} from './billing';
import { createMockConnectTransport } from '../../test-utils/createMockConnectTransport';
import { ApiProvider } from '../../api/api-context';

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
      queries: { retry: false, refetchInterval: 10 },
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

    const accounts = renderHook(() => useBillingAccounts({}, { enabled: false }), { wrapper });
    const assignments = renderHook(() => useTenantBillingAssignments({}, { enabled: false }), {
      wrapper,
    });

    expect(accounts.result.current.fetchStatus).toBe('idle');
    expect(assignments.result.current.fetchStatus).toBe('idle');
    expect(calls).toEqual({ accounts: 0, assignments: 0 });
  });

  it('unwraps provider, account, and assignment reads without background polling', async () => {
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

    const status = renderHook(() => useBillingProviderStatus(), { wrapper });
    const accounts = renderHook(() => useBillingAccounts({}, { enabled: true }), { wrapper });
    const assignments = renderHook(() => useTenantBillingAssignments({}, { enabled: true }), {
      wrapper,
    });

    await waitFor(() => expect(status.result.current.data).toEqual(providerStatus));
    await waitFor(() => expect(accounts.result.current.data).toEqual([billingAccount]));
    await waitFor(() => expect(assignments.result.current.data).toEqual([assignment]));
    expect(calls).toEqual({ status: 1, accounts: 1, assignments: 1 });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(calls).toEqual({ status: 1, accounts: 1, assignments: 1 });
  });

  it('fetches every page before returning accounts and assignments', async () => {
    const accounts = Array.from({ length: 101 }, (_, index) =>
      create(BillingAccountSchema, {
        id: `billing-account-${index}`,
        status: {
          providerKey: 'm360',
          displayName: `Billing account ${index}`,
          baseCurrency: 'USD',
          state: BillingAccountState.ACTIVE,
        },
      }),
    );
    const assignments = Array.from({ length: 101 }, (_, index) =>
      create(TenantBillingAssignmentSchema, {
        id: `assignment-${index}`,
        metadata: { name: `tenant-account-${index}`, tenant: 'tenant-1' },
        spec: { billingAccount: { id: 'billing-account-0' } },
      }),
    );
    const accountPage = [
      ...accounts,
      create(BillingAccountSchema, {
        id: 'billing-account-invalid',
        status: { providerKey: 'm360', displayName: '   ' },
      }),
    ];
    const accountRequests: { offset?: number; limit?: number }[] = [];
    const assignmentRequests: { offset?: number; limit?: number }[] = [];
    const transport = createMockConnectTransport(
      {},
      {
        onBillingAccountsList: (request) => {
          accountRequests.push({ offset: request.offset, limit: request.limit });
          const offset = request.offset ?? 0;
          const items = accountPage.slice(offset, offset + (request.limit ?? accountPage.length));
          return { items, size: items.length, total: accountPage.length };
        },
        onTenantBillingAssignmentsList: (request) => {
          assignmentRequests.push({ offset: request.offset, limit: request.limit });
          const offset = request.offset ?? 0;
          const items = assignments.slice(offset, offset + (request.limit ?? assignments.length));
          return { items, size: items.length, total: assignments.length };
        },
      },
    );
    const { wrapper } = makeWrapper(transport);

    const hooks = renderHook(
      () => ({
        accounts: useBillingAccounts(),
        assignments: useTenantBillingAssignments(),
      }),
      { wrapper },
    );

    await waitFor(() => expect(hooks.result.current.accounts.data).toHaveLength(accounts.length));
    await waitFor(() =>
      expect(hooks.result.current.assignments.data).toHaveLength(assignments.length),
    );

    expect(hooks.result.current.accounts.data?.map(({ id }) => id)).toEqual(
      accounts.map(({ id }) => id),
    );
    expect(hooks.result.current.assignments.data?.map(({ id }) => id)).toEqual(
      assignments.map(({ id }) => id),
    );
    expect(accountRequests).toEqual([
      { offset: 0, limit: 100 },
      { offset: 100, limit: 100 },
    ]);
    expect(assignmentRequests).toEqual([
      { offset: 0, limit: 100 },
      { offset: 100, limit: 100 },
    ]);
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
        accounts: useBillingAccounts(),
        assignments: useTenantBillingAssignments(),
        create: useCreateTenantBillingAssignment(),
        update: useUpdateTenantBillingAssignment(),
      }),
      { wrapper },
    );
    await waitFor(() => expect(hooks.result.current.accounts.data).toEqual([billingAccount]));
    await waitFor(() => expect(hooks.result.current.assignments.data).toEqual([assignment]));

    let created;
    await act(async () => {
      created = await hooks.result.current.create.mutateAsync(assignment);
    });
    expect(created).toMatchObject({ object: { id: 'assignment-1' } });
    await waitFor(() => expect(calls).toEqual({ accounts: 2, assignments: 2 }));

    let updated;
    await act(async () => {
      updated = await hooks.result.current.update.mutateAsync(assignment);
    });
    expect(updated).toMatchObject({ object: { id: 'assignment-1' } });
    expect(updateMaskPaths).toEqual(['spec.billing_account']);
    await waitFor(() => expect(calls).toEqual({ accounts: 3, assignments: 3 }));
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(calls).toEqual({ accounts: 3, assignments: 3 });
  });
});
