import type { ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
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

const wrapperFor = (transport: ReturnType<typeof createMockConnectTransport>) =>
  function Wrapper({ children }: { children: ReactNode }) {
    return <TestProviders transport={transport}>{children}</TestProviders>;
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
    const { result } = renderHook(() => useTenantBilling(), { wrapper: wrapperFor(transport) });

    await waitFor(() => expect(result.current.accounts).toEqual([account]));
    await waitFor(() => expect(result.current.assignments).toEqual([assignment]));

    expect(result.current.configured).toBe(true);
    expect(result.current.isProviderUnavailable).toBe(false);
    expect(result.current.providerName).toBe('M360');
    expect(result.current.listError).toBeNull();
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
    const { result } = renderHook(() => useTenantBilling(), { wrapper: wrapperFor(transport) });

    await waitFor(() =>
      expect(result.current.providerState).toBe(BillingProviderState.NOT_CONFIGURED),
    );

    expect(result.current.configured).toBe(false);
    expect(result.current.isLoading).toBe(false);
    expect(result.current.providerName).toBe('billing provider');
    expect(accountCalls).toBe(0);
    expect(assignmentCalls).toBe(0);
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
