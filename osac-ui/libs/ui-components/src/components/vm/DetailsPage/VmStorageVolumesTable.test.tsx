import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type { ComputeInstanceVolume, StorageTier, Volume } from '@osac/types';
import { VolumeState } from '@osac/types';

import { VmStorageVolumesTable } from './VmStorageVolumesTable';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const makeVolumeEntry = (diskKey: string, volumeId: string): ComputeInstanceVolume =>
  ({ diskKey, volumeId }) as ComputeInstanceVolume;

const makeVolume = ({
  id,
  sizeGib = 10n,
  storageTier = 'fast',
  state = VolumeState.AVAILABLE,
}: {
  id: string;
  sizeGib?: bigint;
  storageTier?: string;
  state?: VolumeState;
}): Volume =>
  ({
    id,
    spec: { sizeGib, storageTier },
    status: { state },
  }) as Volume;

const makeStorageTier = (name: string, description: string): StorageTier =>
  ({ id: `tier-${name}`, metadata: { name }, spec: { description } }) as StorageTier;

describe('VmStorageVolumesTable', () => {
  it('renders one row per status entry with mapped names and Volume details', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        volumes={[
          makeVolumeEntry('boot', 'vol-boot'),
          makeVolumeEntry('disk-1', 'vol-data'),
          makeVolumeEntry('scratch', 'vol-scratch'),
        ]}
      />,
      {
        apiFixtures: {
          volumes: [
            makeVolume({ id: 'vol-boot', sizeGib: 40n, storageTier: 'fast' }),
            makeVolume({ id: 'vol-data', sizeGib: 100n, storageTier: 'slow' }),
            makeVolume({
              id: 'vol-scratch',
              sizeGib: 20n,
              storageTier: 'bulk',
              state: VolumeState.CREATING,
            }),
          ],
        },
      },
    );

    const table = screen.getByRole('grid', { name: 'Virtual machine volumes' });
    expect(within(table).getAllByRole('row')).toHaveLength(4);
    expect(screen.getByRole('columnheader', { name: 'Volume ID' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Disk 1' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'scratch' })).toBeInTheDocument();
    expect(await screen.findByRole('cell', { name: 'vol-boot' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'vol-data' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'vol-scratch' })).toBeInTheDocument();
    expect(await screen.findByText('40 GiB')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getByText('fast')).toBeInTheDocument();
    expect(screen.getByText('slow')).toBeInTheDocument();
    expect(screen.getAllByText('Available')).toHaveLength(2);
    expect(screen.getByText('Creating')).toBeInTheDocument();
  });

  it('loads all Volumes with one filtered list and no per-row get', async () => {
    const onVolumeList = vi.fn().mockResolvedValue({
      items: [makeVolume({ id: 'vol-1', sizeGib: 10n }), makeVolume({ id: 'vol-2', sizeGib: 20n })],
      size: 2,
      total: 2,
    });
    const onVolumeGet = vi.fn();

    renderWithProviders(
      <VmStorageVolumesTable
        volumes={[makeVolumeEntry('boot', 'vol-1'), makeVolumeEntry('disk-1', 'vol-2')]}
      />,
      { transportOverrides: { onVolumeList, onVolumeGet } },
    );

    expect(await screen.findByText('10 GiB')).toBeInTheDocument();
    expect(onVolumeList).toHaveBeenCalledTimes(1);
    const request = onVolumeList.mock.calls[0][0] as { filter?: string };
    expect(request.filter).toBe('this.id in ["vol-1", "vol-2"]');
    expect(onVolumeGet).not.toHaveBeenCalled();
  });

  it('does not query Volumes when there are no status entries', () => {
    const onVolumeList = vi.fn();

    renderWithProviders(<VmStorageVolumesTable volumes={[]} />, {
      transportOverrides: { onVolumeList },
    });

    expect(onVolumeList).not.toHaveBeenCalled();
    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
  });

  it('keeps the row and Volume ID visible with dashes while Volumes load', () => {
    renderWithProviders(
      <VmStorageVolumesTable volumes={[makeVolumeEntry('boot', 'vol-pending')]} />,
      {
        transportOverrides: {
          onVolumeList: () => new Promise(() => undefined),
        },
      },
    );

    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'vol-pending' })).toBeInTheDocument();
    expect(screen.getAllByText('—')).toHaveLength(3);
  });

  it('shows an inline warning and dashes when the Volume list fails', async () => {
    renderWithProviders(
      <VmStorageVolumesTable volumes={[makeVolumeEntry('boot', 'vol-error')]} />,
      {
        transportOverrides: {
          onVolumeList: () => Promise.reject(new Error('list failed')),
        },
      },
    );

    expect(await screen.findByText('Could not load volume details')).toBeInTheDocument();
    expect(screen.getByText('Some volume details could not be loaded.')).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'vol-error' })).toBeInTheDocument();
    expect(screen.getAllByText('—')).toHaveLength(3);
  });

  it('keeps a row and warns when its Volume is missing from the response', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        volumes={[makeVolumeEntry('boot', 'vol-known'), makeVolumeEntry('disk-1', 'vol-missing')]}
      />,
      {
        apiFixtures: { volumes: [makeVolume({ id: 'vol-known', sizeGib: 40n })] },
      },
    );

    expect(await screen.findByText('Some volume details could not be loaded.')).toBeInTheDocument();
    const missingRow = screen.getByRole('cell', { name: 'Disk 1' }).closest('tr');
    expect(missingRow).not.toBeNull();
    expect(within(missingRow as HTMLElement).getByText('vol-missing')).toBeInTheDocument();
    expect(within(missingRow as HTMLElement).getAllByText('—')).toHaveLength(3);
    expect(screen.getByRole('cell', { name: 'vol-known' })).toBeInTheDocument();
    expect(screen.getByText('40 GiB')).toBeInTheDocument();
  });

  it('renders a distinct label for each Volume state', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        volumes={[
          makeVolumeEntry('disk-1', 'vol-creating'),
          makeVolumeEntry('disk-2', 'vol-available'),
          makeVolumeEntry('disk-3', 'vol-failed'),
          makeVolumeEntry('disk-4', 'vol-deleting'),
        ]}
      />,
      {
        apiFixtures: {
          volumes: [
            makeVolume({ id: 'vol-creating', state: VolumeState.CREATING }),
            makeVolume({ id: 'vol-available', state: VolumeState.AVAILABLE }),
            makeVolume({ id: 'vol-failed', state: VolumeState.FAILED }),
            makeVolume({ id: 'vol-deleting', state: VolumeState.DELETING }),
          ],
        },
      },
    );

    expect(await screen.findByText('Creating')).toBeInTheDocument();
    expect(screen.getByText('Available')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('Deleting')).toBeInTheDocument();
  });

  it('paginates above five rows, supports ten rows, and hides the pager at five or fewer', async () => {
    const volumes = Array.from({ length: 21 }, (_, index) =>
      makeVolumeEntry(`disk-${index + 1}`, `vol-${index + 1}`),
    );
    const volumeFixtures = volumes.map((entry, index) =>
      makeVolume({ id: entry.volumeId, sizeGib: BigInt(index + 1) }),
    );

    const { user, rerender } = renderWithProviders(<VmStorageVolumesTable volumes={volumes} />, {
      apiFixtures: { volumes: volumeFixtures },
    });

    expect(await screen.findByText('Disk 5')).toBeInTheDocument();
    expect(screen.queryByText('Disk 6')).not.toBeInTheDocument();
    const table = screen.getByRole('grid', { name: 'Virtual machine volumes' });
    const tableContainer = table.closest('.osac-vm-detail-table-container');
    expect(tableContainer).not.toBeNull();
    const pagination = screen
      .getByRole('button', { name: /next/i })
      .closest('.osac-vm-detail-table-pagination');
    expect(pagination).not.toBeNull();
    expect(pagination).toHaveClass('osac-vm-detail-table-pagination');
    expect(pagination).toHaveClass('pf-m-bottom');
    expect(table?.nextElementSibling).toBe(pagination);

    await user.click(
      within(pagination as HTMLElement).getByRole('button', { name: /1 - 5 of 21/ }),
    );
    expect(screen.getByRole('menuitem', { name: '5 per page' })).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: '10 per page' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: '20 per page' })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: '50 per page' })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: '100 per page' })).not.toBeInTheDocument();

    await user.click(screen.getByRole('menuitem', { name: '10 per page' }));
    expect(await screen.findByText('Disk 10')).toBeInTheDocument();
    expect(screen.queryByText('Disk 11')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /next/i }));
    expect(await screen.findByText('Disk 11')).toBeInTheDocument();

    rerender(<VmStorageVolumesTable volumes={volumes.slice(0, 5)} />);
    expect(screen.queryByRole('button', { name: /next/i })).not.toBeInTheDocument();

    rerender(<VmStorageVolumesTable volumes={volumes.slice(0, 4)} />);
    expect(screen.queryByRole('button', { name: /next/i })).not.toBeInTheDocument();
  });

  it('has no Actions column or copy control', () => {
    renderWithProviders(
      <VmStorageVolumesTable volumes={[makeVolumeEntry('boot', 'vol-actions')]} />,
      { apiFixtures: { volumes: [makeVolume({ id: 'vol-actions' })] } },
    );

    expect(screen.queryByRole('columnheader', { name: 'Actions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /copy/i })).not.toBeInTheDocument();
  });

  it('shows a tier description in a popover when the public tier matches', async () => {
    const { user } = renderWithProviders(
      <VmStorageVolumesTable volumes={[makeVolumeEntry('boot', 'vol-tier')]} />,
      {
        apiFixtures: {
          volumes: [makeVolume({ id: 'vol-tier', storageTier: 'fast' })],
          publicStorageTiers: [makeStorageTier('fast', 'Low latency storage')],
        },
      },
    );

    const tierButton = await screen.findByRole('button', { name: 'fast' });
    await user.click(tierButton);
    expect(await screen.findByText('Low latency storage')).toBeInTheDocument();
  });

  it('falls back to plain tier text when no description is available', async () => {
    renderWithProviders(<VmStorageVolumesTable volumes={[makeVolumeEntry('boot', 'vol-tier')]} />, {
      apiFixtures: {
        volumes: [makeVolume({ id: 'vol-tier', storageTier: 'fast' })],
        publicStorageTiers: [makeStorageTier('fast', '')],
      },
    });

    expect(await screen.findByText('fast')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'fast' })).not.toBeInTheDocument();
  });
});
