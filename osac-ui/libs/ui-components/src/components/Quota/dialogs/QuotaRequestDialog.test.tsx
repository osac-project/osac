import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  type QuotaLimitRequestsCreateRequest,
  QuotaUsageDimensionSchema,
  type QuotaUsageReport,
  QuotaUsageReportSchema,
  ServiceTier,
} from '@osac/types';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaRequestDialog from './QuotaRequestDialog';

const usageReport = (limit: bigint): QuotaUsageReport =>
  create(QuotaUsageReportSchema, {
    tenant: 'tenant1',
    dimensions: [
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.vcpus',
        limit,
        usage: 0n,
      }),
    ],
    projects: [],
  });

const renderDialog = (overrides: MockTransportOverrides = {}) => {
  const onClose = vi.fn();
  const transport = createMockConnectTransport({ enabledServices: [ServiceTier.VMAAS] }, overrides);
  render(
    <TestProviders transport={transport} apiFixtures={{ enabledServices: [ServiceTier.VMAAS] }}>
      <QuotaRequestDialog onClose={onClose} tenant="tenant1" />
    </TestProviders>,
  );
  return { onClose };
};

const selectVcpus = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(screen.getByRole('button', { name: 'Dimension' }));
  await user.click(await screen.findByRole('option', { name: 'vCPUs (cores)' }));
};

describe('QuotaRequestDialog', () => {
  it('submits the absolute limit and the requested increase', async () => {
    const user = userEvent.setup();
    let createRequest: QuotaLimitRequestsCreateRequest | undefined;
    renderDialog({
      onQuotaUsageGet: () => ({ report: usageReport(100n) }),
      onQuotaLimitRequestsCreate: (request) => {
        createRequest = request;
        return { object: request.object };
      },
    });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'Requested increase (cores)' });
    await user.clear(input);
    await user.type(input, '10');
    const submit = screen.getByRole('button', { name: 'Submit request' });
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => expect(createRequest?.object?.spec?.requestedValue).toBe(110n));
    expect(createRequest?.object?.metadata?.annotations).toMatchObject({
      'osac.openshift.io/requested-delta': '10',
    });
  });

  it('rejects a decrease because requests are increases only', async () => {
    const user = userEvent.setup();
    renderDialog({ onQuotaUsageGet: () => ({ report: usageReport(100n) }) });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'Requested increase (cores)' });
    await user.clear(input);
    await user.type(input, '-1');
    await user.tab();

    expect(await screen.findByText('Enter an increase greater than zero.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Submit request' })).toBeDisabled();
  });

  it('keeps submit disabled until the usage report arrives', async () => {
    const user = userEvent.setup();
    let resolveUsage: ((value: { report: QuotaUsageReport }) => void) | undefined;
    const pendingUsage = new Promise<{ report: QuotaUsageReport }>((resolve) => {
      resolveUsage = resolve;
    });
    renderDialog({ onQuotaUsageGet: () => pendingUsage });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'Requested increase (cores)' });
    await user.clear(input);
    await user.type(input, '10');

    expect(screen.getByRole('button', { name: /Submit request/ })).toBeDisabled();
    expect(screen.getByText('Loading current limit…')).toBeInTheDocument();

    await act(async () => {
      resolveUsage?.({ report: usageReport(100n) });
      await pendingUsage;
    });

    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Submit request/ })).toBeEnabled(),
    );
  });

  it('revalidates an entered increase when the usage report arrives', async () => {
    const user = userEvent.setup();
    let resolveUsage: ((value: { report: QuotaUsageReport }) => void) | undefined;
    const pendingUsage = new Promise<{ report: QuotaUsageReport }>((resolve) => {
      resolveUsage = resolve;
    });
    renderDialog({ onQuotaUsageGet: () => pendingUsage });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'Requested increase (cores)' });
    await user.clear(input);
    await user.type(input, '9223372036854775807');
    await user.tab();

    await act(async () => {
      resolveUsage?.({ report: usageReport(100n) });
      await pendingUsage;
    });

    expect(
      await screen.findByText('The increase would exceed the maximum limit.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Submit request' })).toBeDisabled();
  });

  it('shows a usage error and blocks submission', async () => {
    const user = userEvent.setup();
    renderDialog({
      onQuotaUsageGet: () => {
        throw new ConnectError('usage unavailable', Code.Unavailable);
      },
    });

    await selectVcpus(user);

    expect(await screen.findByText('Failed to load the current limit')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Submit request' })).toBeDisabled();
  });
});
