import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { ComputeInstance } from '@osac/types';
import { ComputeInstances } from '@osac/types';

import VmDeleteConfirmModal from './VmDeleteConfirmModal';
import { useListResource } from '../../api/use-resource';
import { renderWithProviders } from '../../test-utils/TestProviders';

const vm = {
  id: 'vm-1',
  metadata: { name: 'test-vm', project: 'test-project' },
} as ComputeInstance;

const vmWithVolumes = {
  ...vm,
  status: {
    volumes: [
      { diskKey: 'boot-disk', volumeId: 'vol-111' },
      { diskKey: 'data-disk', volumeId: 'vol-222' },
    ],
  },
} as unknown as ComputeInstance;

const vmWithOneVolume = {
  ...vm,
  status: { volumes: [{ diskKey: 'boot-disk', volumeId: 'vol-111' }] },
} as unknown as ComputeInstance;

const ComputeInstanceListObserver = () => {
  useListResource(ComputeInstances);
  return null;
};

const renderModal = (
  instance: ComputeInstance,
  deleteImpl = vi.fn((): Record<string, never> => ({})),
) => {
  const onClose = vi.fn();
  const onSuccess = vi.fn();
  const view = renderWithProviders(
    <>
      <ComputeInstanceListObserver />
      <VmDeleteConfirmModal vm={instance} onClose={onClose} onSuccess={onSuccess} />
    </>,
    {
      transport: createRouterTransport((router) => {
        router.service(ComputeInstances, {
          list: () => ({ items: [], size: 0, total: 0 }),
          delete: deleteImpl,
        });
      }),
    },
  );
  return { ...view, onClose, onSuccess, deleteImpl };
};

describe('VmDeleteConfirmModal', () => {
  it('refreshes the VM list after a successful delete', async () => {
    const list = vi.fn(() => ({ items: [], size: 0, total: 0 }));
    const transport = createRouterTransport((router) => {
      router.service(ComputeInstances, {
        list,
        delete: () => ({}),
      });
    });

    const { user } = renderWithProviders(
      <>
        <ComputeInstanceListObserver />
        <VmDeleteConfirmModal vm={vm} onClose={vi.fn()} onSuccess={vi.fn()} />
      </>,
      { transport },
    );

    await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole('button', { name: /^Delete$/i }));

    await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
  });

  it('names the attached disk count when the VM has registered volumes', () => {
    renderModal(vmWithVolumes);

    const body = screen.getByRole('dialog').textContent ?? '';
    expect(body).toContain('This also permanently deletes 2 attached disks.');
    expect(body).toContain('This action cannot be undone.');
    expect(body).not.toContain('This permanently deletes the compute instance.');
    expect(body.match(/This action cannot be undone\./g)).toHaveLength(1);
  });

  it('uses the singular disk form for a single attached volume', () => {
    renderModal(vmWithOneVolume);

    const body = screen.getByRole('dialog').textContent ?? '';
    expect(body).toContain('This also permanently deletes 1 attached disk.');
  });

  it('keeps the current message without a disk count when no volumes are registered', () => {
    renderModal(vm);

    expect(
      screen.getByText(
        'This permanently deletes the compute instance. This action cannot be undone.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/attached disks?/)).not.toBeInTheDocument();
  });

  it('does not list individual disks or volume IDs', () => {
    renderModal(vmWithVolumes);

    expect(screen.queryByText(/boot-disk|data-disk|vol-111|vol-222/)).not.toBeInTheDocument();
  });

  it('calls delete with the VM id on confirm and closes on cancel', async () => {
    const { user, onClose, deleteImpl } = renderModal(vmWithVolumes);

    await user.click(screen.getByRole('button', { name: /^Delete$/i }));
    await waitFor(() => expect(deleteImpl).toHaveBeenCalled());
    const request = deleteImpl.mock.calls.at(0)?.at(0) as { id?: string } | undefined;
    expect(request?.id).toBe('vm-1');

    await user.click(screen.getByRole('button', { name: /Cancel/i }));
    expect(onClose).toHaveBeenCalled();
  });
});
