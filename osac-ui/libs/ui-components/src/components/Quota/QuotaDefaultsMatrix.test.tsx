import { create } from '@bufbuild/protobuf';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaDefaultLimitSchema } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaDefaultsMatrix from './QuotaDefaultsMatrix';
import type { QuotaDimensionInfo } from './quotaDimensions';
import { quotaResourceName } from './quotaDimensions';

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
}));

vi.mock('../../api/v1/quota', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/v1/quota')>();
  const defaults = [
    create(QuotaDefaultLimitSchema, {
      id: 'default-standard-hosts',
      metadata: { name: 'bare-metal-instances-standard-abc1234' },
      spec: { dimension: 'bare_metal.instances.standard', value: 6n },
    }),
    create(QuotaDefaultLimitSchema, {
      id: 'default-vcpus',
      metadata: { name: 'compute-vcpus', version: 4 },
      spec: { dimension: 'compute.vcpus', value: 64n },
    }),
  ];
  return {
    ...actual,
    useQuotaDefaults: () =>
      ({
        data: { items: defaults },
        isLoading: false,
        error: null,
      }) as unknown as ReturnType<typeof actual.useQuotaDefaults>,
    useCreateQuotaDefaultLimit: () =>
      ({ mutateAsync: mocks.create }) as unknown as ReturnType<
        typeof actual.useCreateQuotaDefaultLimit
      >,
    useUpdateQuotaDefaultLimit: () =>
      ({ mutateAsync: mocks.update }) as unknown as ReturnType<
        typeof actual.useUpdateQuotaDefaultLimit
      >,
    useDeleteQuotaDefaultLimit: () =>
      ({ mutateAsync: mocks.remove }) as unknown as ReturnType<
        typeof actual.useDeleteQuotaDefaultLimit
      >,
  };
});

const dimensions: readonly QuotaDimensionInfo[] = [
  {
    id: 'bare_metal.instances.standard',
    label: 'Bare metal (Standard)',
    unit: 'hosts',
    domain: 'Bare metal',
    order: 11,
  },
  {
    id: 'caas.control_planes',
    label: 'Control planes',
    unit: 'clusters',
    domain: 'Clusters',
    order: 20,
  },
  { id: 'compute.vcpus', label: 'vCPUs', unit: 'cores', domain: 'Compute', order: 30 },
  { id: 'compute.memory_gib', label: 'Memory', unit: 'GiB', domain: 'Compute', order: 31 },
  { id: 'storage.volumes', label: 'Volumes', unit: 'volumes', domain: 'Storage', order: 40 },
  { id: 'images.count', label: 'Uploaded images', unit: 'images', domain: 'Images', order: 50 },
  { id: 'network.external_ips', label: 'Public IPs', unit: 'IPs', domain: 'Networking', order: 60 },
];

const renderMatrix = () =>
  render(
    <TestProviders>
      <QuotaDefaultsMatrix dimensions={dimensions} />
    </TestProviders>,
  );

describe('QuotaDefaultsMatrix', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.create.mockResolvedValue({ object: { id: 'created-default' } });
    mocks.update.mockResolvedValue({ object: { id: 'default-vcpus' } });
    mocks.remove.mockResolvedValue({});
  });

  it('groups dimensions by service area and shows the loaded defaults', () => {
    renderMatrix();

    const headings = screen
      .getAllByRole('heading', { level: 3 })
      .map((heading) => heading.textContent);
    expect(headings).toEqual([
      'Bare metal',
      'Clusters',
      'Virtual machines',
      'Block storage',
      'Images',
      'Networking',
    ]);

    expect(
      screen.getByRole('heading', { name: 'Bare metal (Standard) (hosts)' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'vCPUs (cores)' })).toBeInTheDocument();
    expect(screen.getByLabelText('Bare metal (Standard) default limit')).toHaveValue(6);
    expect(screen.getByLabelText('vCPUs default limit')).toHaveValue(64);
    expect(screen.getByLabelText('Memory default limit')).toHaveValue(0);
  });

  it('disables Save until a stepper changes a value and Discard reverts it', async () => {
    const user = userEvent.setup();
    renderMatrix();

    const save = screen.getByRole('button', { name: 'Save' });
    expect(save).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Discard' })).toBeDisabled();

    await user.click(screen.getByRole('button', { name: 'Increase vCPUs default' }));

    expect(screen.getByLabelText('vCPUs default limit')).toHaveValue(65);
    expect(save).toBeEnabled();

    await user.click(screen.getByRole('button', { name: 'Discard' }));

    expect(screen.getByLabelText('vCPUs default limit')).toHaveValue(64);
    expect(save).toBeDisabled();
  });

  it('updates changed defaults and creates absent ones on Save', async () => {
    const user = userEvent.setup();
    renderMatrix();

    await user.click(screen.getByRole('button', { name: 'Increase vCPUs default' }));
    await user.click(screen.getByRole('button', { name: 'Increase Memory default' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => {
      expect(mocks.update).toHaveBeenCalledWith({
        object: {
          id: 'default-vcpus',
          metadata: { name: 'compute-vcpus', version: 4 },
          spec: { dimension: 'compute.vcpus', value: 65n },
        },
        updateMask: { paths: ['spec.value'] },
        lock: true,
      });
    });
    expect(mocks.create).toHaveBeenCalledWith({
      object: {
        metadata: { name: quotaResourceName('compute.memory_gib') },
        spec: { dimension: 'compute.memory_gib', value: 1n },
      },
    });
    expect(await screen.findByText('Default limits saved')).toBeInTheDocument();
  });

  it('shows an inline alert when saving fails', async () => {
    const user = userEvent.setup();
    mocks.update.mockRejectedValue(new Error('backend unavailable'));
    renderMatrix();

    await user.click(screen.getByRole('button', { name: 'Increase vCPUs default' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Failed to save the default limits')).toBeInTheDocument();
    expect(screen.getByText('backend unavailable')).toBeInTheDocument();
    expect(mocks.create).not.toHaveBeenCalled();
  });
});
