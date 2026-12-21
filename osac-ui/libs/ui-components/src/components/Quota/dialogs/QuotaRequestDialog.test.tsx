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
  it('submits the absolute limit and a signed delta annotation', async () => {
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
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.clear(input);
    await user.type(input, '150');
    expect(
      screen.getByText('Current: 100 cores → New limit: 150 cores (+50 cores)'),
    ).toBeInTheDocument();
    const submit = screen.getByRole('button', { name: 'Submit request' });
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => expect(createRequest?.object?.spec?.requestedValue).toBe(150n));
    expect(createRequest?.object?.metadata?.annotations).toMatchObject({
      'osac.openshift.io/requested-delta': '50',
    });
  });

  it('allows requesting a lower limit', async () => {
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
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.clear(input);
    await user.type(input, '48');
    expect(
      screen.getByText('Current: 100 cores → New limit: 48 cores (-52 cores)'),
    ).toBeInTheDocument();
    const submit = screen.getByRole('button', { name: 'Submit request' });
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => expect(createRequest?.object?.spec?.requestedValue).toBe(48n));
    expect(createRequest?.object?.metadata?.annotations).toMatchObject({
      'osac.openshift.io/requested-delta': '-52',
    });
  });

  it('allows a zero request to freeze the limit', async () => {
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
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.clear(input);
    await user.type(input, '0');
    const submit = screen.getByRole('button', { name: 'Submit request' });
    await waitFor(() => expect(submit).toBeEnabled());
    await user.click(submit);

    await waitFor(() => expect(createRequest?.object?.spec?.requestedValue).toBe(0n));
    expect(createRequest?.object?.metadata?.annotations).toMatchObject({
      'osac.openshift.io/requested-delta': '-100',
    });
  });

  it('blocks a request that matches the current limit', async () => {
    const user = userEvent.setup();
    renderDialog({ onQuotaUsageGet: () => ({ report: usageReport(100n) }) });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.clear(input);
    await user.type(input, '100');
    await user.tab();

    expect(await screen.findByText('The new limit matches the current limit.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Submit request' })).toBeDisabled();
  });

  it('rejects a negative sign at the keyboard', async () => {
    const user = userEvent.setup();
    renderDialog({ onQuotaUsageGet: () => ({ report: usageReport(100n) }) });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.clear(input);
    await user.type(input, '-1');

    expect(input).toHaveValue('1');
  });

  it('keeps submit disabled until the usage report arrives', async () => {
    const user = userEvent.setup();
    let resolveUsage: ((value: { report: QuotaUsageReport }) => void) | undefined;
    const pendingUsage = new Promise<{ report: QuotaUsageReport }>((resolve) => {
      resolveUsage = resolve;
    });
    renderDialog({ onQuotaUsageGet: () => pendingUsage });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    expect(input).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Increase value' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Decrease value' })).toBeDisabled();
    expect(screen.getByRole('button', { name: /Submit request/ })).toBeDisabled();
    expect(screen.getByText('Loading current limit…')).toBeInTheDocument();

    await act(async () => {
      resolveUsage?.({ report: usageReport(100n) });
      await pendingUsage;
    });

    await waitFor(() => expect(input).toBeEnabled());
    await user.type(input, '10');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: /Submit request/ })).toBeEnabled(),
    );
  });

  it('revalidates an entered limit against the loaded usage report', async () => {
    const user = userEvent.setup();
    let resolveUsage: ((value: { report: QuotaUsageReport }) => void) | undefined;
    const pendingUsage = new Promise<{ report: QuotaUsageReport }>((resolve) => {
      resolveUsage = resolve;
    });
    renderDialog({ onQuotaUsageGet: () => pendingUsage });

    await selectVcpus(user);
    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    expect(input).toBeDisabled();

    await act(async () => {
      resolveUsage?.({ report: usageReport(100n) });
      await pendingUsage;
    });

    await waitFor(() => expect(input).toBeEnabled());
    await user.type(input, '100');
    await user.tab();

    expect(await screen.findByText('The new limit matches the current limit.')).toBeInTheDocument();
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
