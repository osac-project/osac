import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { QuotaLimitRequestSchema, QuotaLimitRequestState, ServiceTier } from '@osac/types';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaRequestsTable from './QuotaRequestsTable';

const pendingRequest = create(QuotaLimitRequestSchema, {
  id: 'request-vcpus',
  metadata: {
    name: 'compute-vcpus',
    tenant: 'tenant1',
    project: '',
    annotations: { 'osac.openshift.io/requested-delta': '16' },
    version: 2,
  },
  spec: { dimension: 'compute.vcpus', requestedValue: 48n },
  status: { state: QuotaLimitRequestState.PENDING },
});

const renderTable = (overrides: MockTransportOverrides, tenant?: string) => {
  const transport = createMockConnectTransport({ enabledServices: [ServiceTier.VMAAS] }, overrides);
  render(
    <TestProviders transport={transport} apiFixtures={{ enabledServices: [ServiceTier.VMAAS] }}>
      <QuotaRequestsTable canReview={!tenant} canWithdraw={!!tenant} tenant={tenant} />
    </TestProviders>,
  );
};

describe('QuotaRequestsTable API failures', () => {
  it('keeps provider denial available when additional limit queries fail', async () => {
    const user = userEvent.setup();
    renderTable({
      onQuotaLimitRequestsList: () => ({
        items: [pendingRequest],
        size: 1,
        total: 1,
      }),
      onQuotaDefaultLimitsList: () => {
        throw new ConnectError('defaults unavailable', Code.Unavailable);
      },
      onQuotaLimitsList: () => ({ items: [], size: 0, total: 0 }),
    });

    const deny = await screen.findByRole('button', { name: 'Deny' });
    expect(screen.getByRole('button', { name: 'Review' })).toBeInTheDocument();
    expect(await screen.findByText('Failed to load the current limit')).toBeInTheDocument();
    expect(screen.getByText('48 cores')).toBeInTheDocument();
    await user.click(deny);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('button', { name: 'Deny' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Approve' })).toBeInTheDocument();
  });

  it('keeps tenant withdrawal available when the usage query fails', async () => {
    const user = userEvent.setup();
    renderTable(
      {
        onQuotaLimitRequestsList: () => ({
          items: [pendingRequest],
          size: 1,
          total: 1,
        }),
        onQuotaUsageGet: () => {
          throw new ConnectError('usage unavailable', Code.Unavailable);
        },
      },
      'tenant1',
    );

    const actions = await screen.findByRole('button', {
      name: 'Actions for vCPUs request from tenant1',
    });
    expect(await screen.findByText('Failed to load the current limit')).toBeInTheDocument();
    expect(screen.getByText('48 cores')).toBeInTheDocument();
    await user.click(actions);

    expect(await screen.findByRole('menuitem', { name: 'Withdraw' })).toBeInTheDocument();
  });
});
