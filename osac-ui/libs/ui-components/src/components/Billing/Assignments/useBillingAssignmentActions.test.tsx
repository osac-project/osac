import type { ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import { useBillingAssignmentActions } from './useBillingAssignmentActions';
import { createMockConnectTransport } from '../../../test-utils/createMockConnectTransport';
import { TestProviders } from '../../../test-utils/TestProviders';

const currentAssignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 'tenant-a', version: 3 },
  spec: { billingAccount: { id: 'account-a' } },
  status: { effectiveFromTimestamp: timestampFromDate(new Date('2026-06-18T13:00:00Z')) },
});

const supersededAssignment = create(TenantBillingAssignmentSchema, {
  id: 'assignment-a',
  metadata: { name: 'assignment-a', tenant: 'tenant-a' },
  spec: { billingAccount: { id: 'account-a' } },
  status: { effectiveToTimestamp: timestampFromDate(new Date('2026-06-19T13:00:00Z')) },
});

const wrapperFor = (transport: ReturnType<typeof createMockConnectTransport>) =>
  function Wrapper({ children }: { children: ReactNode }) {
    return <TestProviders transport={transport}>{children}</TestProviders>;
  };

const refetchStub = () =>
  vi.fn().mockResolvedValue({ isError: false, error: null, data: { items: [] } });

describe('useBillingAssignmentActions', () => {
  it('re-submits a current assignment and reports the resulting state', async () => {
    let updateMaskPaths: string[] | undefined;
    let updatedAccountId: string | undefined;
    const transport = createMockConnectTransport(
      {},
      {
        onTenantBillingAssignmentUpdate: (request) => {
          updateMaskPaths = request.updateMask?.paths;
          updatedAccountId = request.object?.spec?.billingAccount?.id;
          return {
            object: create(TenantBillingAssignmentSchema, {
              id: 'assignment-a',
              status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
            }),
          };
        },
      },
    );
    const { result } = renderHook(
      () =>
        useBillingAssignmentActions({
          refetchAccounts: refetchStub(),
          refetchAssignments: refetchStub(),
        }),
      { wrapper: wrapperFor(transport) },
    );

    await act(async () => {
      await result.current.resubmitAssignment(currentAssignment);
    });

    expect(updateMaskPaths).toEqual(['spec.billing_account.id']);
    expect(updatedAccountId).toBe('account-a');
    expect(result.current.operationAlert).toBeUndefined();
    expect(result.current.operationResult).toBe('Assignment re-submitted: Billing connected');
    expect(result.current.isSubmitting).toBe(false);
    expect(result.current.resubmittingAssignmentId).toBe('');
  });

  it('refuses to re-submit an assignment that is no longer current', async () => {
    const update = vi.fn();
    const transport = createMockConnectTransport({}, { onTenantBillingAssignmentUpdate: update });
    const { result } = renderHook(
      () =>
        useBillingAssignmentActions({
          refetchAccounts: refetchStub(),
          refetchAssignments: refetchStub(),
        }),
      { wrapper: wrapperFor(transport) },
    );

    await act(async () => {
      await result.current.resubmitAssignment(supersededAssignment);
    });

    expect(update).not.toHaveBeenCalled();
    expect(result.current.operationAlert).toEqual({
      variant: 'warning',
      title: 'Billing assignment changed',
      message:
        'This assignment is no longer current. Refresh the billing page before re-submitting it.',
    });
    expect(result.current.isSubmitting).toBe(false);
  });

  it('maps a failed write and refreshes both billing lists', async () => {
    const refetchAccounts = refetchStub();
    const refetchAssignments = refetchStub();
    const transport = createMockConnectTransport(
      {},
      {
        onTenantBillingAssignmentUpdate: () => {
          throw new ConnectError('provider down', Code.Unavailable);
        },
      },
    );
    const { result } = renderHook(
      () => useBillingAssignmentActions({ refetchAccounts, refetchAssignments }),
      { wrapper: wrapperFor(transport) },
    );

    await act(async () => {
      await result.current.resubmitAssignment(currentAssignment);
    });

    await waitFor(() =>
      expect(result.current.operationAlert).toMatchObject({
        variant: 'danger',
        error: { rawMessage: 'provider down' },
      }),
    );
    expect(result.current.operationResult).toBe('');
    expect(refetchAccounts).toHaveBeenCalledTimes(1);
    expect(refetchAssignments).toHaveBeenCalledTimes(1);
  });
});
