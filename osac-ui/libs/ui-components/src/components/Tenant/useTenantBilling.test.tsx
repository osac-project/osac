import type { ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import { useTenantBilling } from './useTenantBilling';
import { createMockConnectTransport } from '../../test-utils/createMockConnectTransport';
import { TestProviders } from '../../test-utils/TestProviders';

const account = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Harborline Capital', state: BillingAccountState.ACTIVE },
});

const assignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 'tenant-a' },
  spec: { billingAccount: { id: account.id } },
  status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
});

const wrapperFor = (
  transport: ReturnType<typeof createMockConnectTransport>,
  role: 'admin' | 'tenant-user' = 'admin',
) =>
  function Wrapper({ children }: { children: ReactNode }) {
    return (
      <TestProviders transport={transport} session={{ role }}>
        {children}
      </TestProviders>
    );
  };

describe('useTenantBilling', () => {
  it('reads accounts and assignments once the provider is available', async () => {
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onBillingAccountsList: () => ({ items: [account] }),
        onTenantBillingAssignmentsList: () => ({ items: [assignment] }),
      },
    );
    const { result } = renderHook(
      () => useTenantBilling(undefined, { includeSetupFilterAssignments: true }),
      { wrapper: wrapperFor(transport) },
    );

    await waitFor(() => expect(result.current.accounts).toEqual([account]));
    await waitFor(() => expect(result.current.assignments).toEqual([assignment]));

    expect(result.current.configured).toBe(true);
    expect(result.current.isProviderUnavailable).toBe(false);
    expect(result.current.listError).toBeNull();
  });

  it('scopes assignment reads to the details tenant', async () => {
    const assignmentFilters: Array<string | undefined> = [];
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onTenantBillingAssignmentsList: (req) => {
          assignmentFilters.push(req.filter);
          return { items: [assignment] };
        },
      },
    );
    const { result } = renderHook(() => useTenantBilling('tenant-a'), {
      wrapper: wrapperFor(transport),
    });

    await waitFor(() => expect(result.current.assignments).toEqual([assignment]));

    expect(assignmentFilters).toEqual(['this.metadata.tenant == "tenant-a"']);
  });

  it('reports loading while another tenant slows the previous assignments as placeholder data', async () => {
    const tenantBAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-b',
      metadata: { name: 'assignment-b', tenant: 'tenant-b' },
      spec: { billingAccount: { id: account.id } },
      status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
    });
    let releaseTenantB: () => void = () => {};
    const tenantBGate = new Promise<void>((resolve) => {
      releaseTenantB = resolve;
    });
    const assignmentFilters: Array<string | undefined> = [];

    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onTenantBillingAssignmentsList: async (req) => {
          assignmentFilters.push(req.filter);
          if (req.filter?.includes('tenant-b')) {
            await tenantBGate;
            return { items: [tenantBAssignment] };
          }
          return { items: [assignment] };
        },
      },
    );
    const { result, rerender } = renderHook(
      ({ tenantId }: { tenantId: string }) => useTenantBilling(tenantId),
      { initialProps: { tenantId: 'tenant-a' }, wrapper: wrapperFor(transport) },
    );

    await waitFor(() => expect(result.current.assignments).toEqual([assignment]));
    expect(result.current.assignmentsIsLoading).toBe(false);

    rerender({ tenantId: 'tenant-b' });

    await waitFor(() => expect(assignmentFilters).toContain('this.metadata.tenant == "tenant-b"'));
    // The assignment query still holds tenant-a's items as placeholder data for tenant-b.
    expect(result.current.assignments).toEqual([assignment]);
    expect(result.current.assignmentsIsLoading).toBe(true);
    expect(result.current.isLoading).toBe(true);

    releaseTenantB();

    await waitFor(() => expect(result.current.assignments).toEqual([tenantBAssignment]));
    expect(result.current.assignmentsIsLoading).toBe(false);
    expect(result.current.isLoading).toBe(false);
  });

  it('scopes list display assignments to the supplied tenant IDs', async () => {
    const assignmentFilters: Array<string | undefined> = [];
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onTenantBillingAssignmentsList: (req) => {
          assignmentFilters.push(req.filter);
          return { items: [assignment] };
        },
      },
    );
    const { result } = renderHook(
      () => useTenantBilling(undefined, { tenantIds: ['tenant-a', 'tenant-b'] }),
      { wrapper: wrapperFor(transport) },
    );

    await waitFor(() => expect(result.current.assignments).toEqual([assignment]));

    expect(assignmentFilters).toEqual(['this.metadata.tenant in ["tenant-a", "tenant-b"]']);
  });

  it('does not read setup-filter assignments unless a billing-dependent filter is selected', async () => {
    let assignmentCalls = 0;
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onTenantBillingAssignmentsList: () => {
          assignmentCalls += 1;
          return { items: [assignment] };
        },
      },
    );
    const { result } = renderHook(() => useTenantBilling(), { wrapper: wrapperFor(transport) });

    await waitFor(() => expect(result.current.configured).toBe(true));
    await waitFor(() => expect(result.current.isLoading).toBe(false));

    expect(result.current.assignments).toBeUndefined();
    expect(assignmentCalls).toBe(0);
  });

  it('skips the billing reads when billing is not configured', async () => {
    let accountCalls = 0;
    let assignmentCalls = 0;
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.NOT_CONFIGURED },
        }),
        onBillingAccountsList: () => {
          accountCalls += 1;
          return { items: [] };
        },
        onTenantBillingAssignmentsList: () => {
          assignmentCalls += 1;
          return { items: [] };
        },
      },
    );
    const { result } = renderHook(
      () => useTenantBilling(undefined, { includeSetupFilterAssignments: true }),
      { wrapper: wrapperFor(transport) },
    );

    await waitFor(() =>
      expect(result.current.providerState).toBe(BillingProviderState.NOT_CONFIGURED),
    );

    expect(result.current.configured).toBe(false);
    expect(result.current.isLoading).toBe(false);
    expect(accountCalls).toBe(0);
    expect(assignmentCalls).toBe(0);
  });

  it('skips billing reads and errors when the user lacks billing permission', async () => {
    let statusCalls = 0;
    let accountCalls = 0;
    let assignmentCalls = 0;
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => {
          statusCalls += 1;
          throw new ConnectError('status denied', Code.PermissionDenied);
        },
        onBillingAccountsList: () => {
          accountCalls += 1;
          throw new ConnectError('accounts denied', Code.PermissionDenied);
        },
        onTenantBillingAssignmentsList: () => {
          assignmentCalls += 1;
          throw new ConnectError('assignments denied', Code.PermissionDenied);
        },
      },
    );
    const { result } = renderHook(() => useTenantBilling(), {
      wrapper: wrapperFor(transport, 'tenant-user'),
    });

    await waitFor(() => expect(result.current.configured).toBe(false));

    expect(result.current.providerState).toBe(BillingProviderState.NOT_CONFIGURED);
    expect(result.current.providerStatusError).toBeNull();
    expect(result.current.accountsError).toBeNull();
    expect(result.current.assignmentsError).toBeNull();
    expect(result.current.listError).toBeNull();
    expect(result.current.accounts).toBeUndefined();
    expect(result.current.assignments).toBeUndefined();
    expect(statusCalls).toBe(0);
    expect(accountCalls).toBe(0);
    expect(assignmentCalls).toBe(0);
  });

  it('surfaces both list errors while preserving each query error', async () => {
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
        onBillingAccountsList: () => {
          throw new ConnectError('accounts failed', Code.Unavailable);
        },
        onTenantBillingAssignmentsList: () => {
          throw new ConnectError('assignments failed', Code.Unavailable);
        },
      },
    );
    const { result } = renderHook(
      () => useTenantBilling(undefined, { includeSetupFilterAssignments: true }),
      { wrapper: wrapperFor(transport) },
    );

    await waitFor(() =>
      expect(result.current.listError).toMatchObject({
        message: 'accounts failed; assignments failed',
      }),
    );

    expect(result.current.accountsError).toMatchObject({ rawMessage: 'accounts failed' });
    expect(result.current.assignmentsError).toMatchObject({ rawMessage: 'assignments failed' });
  });

  it('flags an unreachable provider while still treating billing as configured', async () => {
    const transport = createMockConnectTransport(
      {},
      {
        onBillingProviderStatusGet: () => ({
          object: { state: BillingProviderState.UNAVAILABLE, providerKey: 'm360' },
        }),
      },
    );
    const { result } = renderHook(() => useTenantBilling(), { wrapper: wrapperFor(transport) });

    await waitFor(() =>
      expect(result.current.providerState).toBe(BillingProviderState.UNAVAILABLE),
    );

    expect(result.current.configured).toBe(true);
    expect(result.current.isProviderUnavailable).toBe(true);
  });
});
