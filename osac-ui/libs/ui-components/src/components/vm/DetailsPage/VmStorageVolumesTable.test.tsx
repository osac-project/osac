import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { type ComputeInstanceVolume, type Volume, VolumeState } from '@osac/types';

import { VmStorageVolumesTable } from './VmStorageVolumesTable';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const makeEntry = (diskKey: string, volumeId: string): ComputeInstanceVolume =>
  ({ diskKey, volumeId }) as ComputeInstanceVolume;

const makeVolume = ({
  id,
  name = `ci-${id}`,
  sizeGib = 10n,
  storageTier = 'fast',
  state = VolumeState.AVAILABLE,
}: {
  id: string;
  name?: string;
  sizeGib?: bigint;
  storageTier?: string;
  state?: VolumeState;
}): Volume =>
  ({
    id,
    metadata: { name },
    spec: { sizeGib, storageTier },
    status: { state },
  }) as Volume;

describe('VmStorageVolumesTable', () => {
  it('renders one row per status entry with mapped names and Volume details', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        entries={[
          makeEntry('boot', 'vol-boot'),
          makeEntry('disk-1', 'vol-data'),
          makeEntry('scratch', 'vol-scratch'),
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

    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Disk 1' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'scratch' })).toBeInTheDocument();
    expect(await screen.findByRole('cell', { name: 'ci-vol-boot' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-vol-data' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-vol-scratch' })).toBeInTheDocument();
    expect(screen.queryByText('vol-boot')).not.toBeInTheDocument();

    expect(await screen.findByText('40 GiB')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getByText('fast')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'fast' })).not.toBeInTheDocument();
    expect(screen.getByText('slow')).toBeInTheDocument();
    expect(screen.getAllByText('Attached')).toHaveLength(2);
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
        entries={[makeEntry('boot', 'vol-1'), makeEntry('disk-1', 'vol-2')]}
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

    renderWithProviders(<VmStorageVolumesTable entries={[]} />, {
      transportOverrides: { onVolumeList },
    });

    expect(onVolumeList).not.toHaveBeenCalled();
    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
  });

  it('keeps the disk row visible with dashes while Volumes load', () => {
    renderWithProviders(<VmStorageVolumesTable entries={[makeEntry('boot', 'vol-pending')]} />, {
      transportOverrides: {
        onVolumeList: () => new Promise(() => undefined),
      },
    });

    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.queryByText('vol-pending')).not.toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-boot' })).toBeInTheDocument();
    expect(screen.getAllByText('—')).toHaveLength(3);
  });

  it('shows an inline warning and dashes when the Volume list fails', async () => {
    renderWithProviders(<VmStorageVolumesTable entries={[makeEntry('boot', 'vol-error')]} />, {
      transportOverrides: {
        onVolumeList: () => Promise.reject(new Error('list failed')),
      },
    });

    expect(await screen.findByText('Could not load volume details')).toBeInTheDocument();
    expect(screen.getByText('Some volume details could not be loaded.')).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.queryByText('vol-error')).not.toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-boot' })).toBeInTheDocument();
    expect(screen.getAllByText('—')).toHaveLength(3);
  });

  it('keeps a row and warns when its Volume is missing from the response', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        entries={[makeEntry('boot', 'vol-known'), makeEntry('disk-1', 'vol-missing')]}
      />,
      {
        apiFixtures: { volumes: [makeVolume({ id: 'vol-known', sizeGib: 40n })] },
      },
    );

    expect(await screen.findByText('Some volume details could not be loaded.')).toBeInTheDocument();
    const missingRow = screen.getByRole('cell', { name: 'Disk 1' }).closest('tr');
    expect(missingRow).not.toBeNull();
    expect(within(missingRow as HTMLElement).getByText('ci-42-disk-1')).toBeInTheDocument();
    expect(within(missingRow as HTMLElement).getAllByText('—')).toHaveLength(3);
    expect(screen.getByRole('cell', { name: 'ci-vol-known' })).toBeInTheDocument();
    expect(screen.getByText('40 GiB')).toBeInTheDocument();
  });

  it('renders a distinct label for each Volume state', async () => {
    renderWithProviders(
      <VmStorageVolumesTable
        entries={[
          makeEntry('disk-1', 'vol-creating'),
          makeEntry('disk-2', 'vol-available'),
          makeEntry('disk-3', 'vol-failed'),
          makeEntry('disk-4', 'vol-deleting'),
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
    expect(screen.getByText('Attached')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('Deleting')).toBeInTheDocument();
  });

  it('paginates above five rows, supports ten rows, and hides the pager at five or fewer', async () => {
    const entries = Array.from({ length: 21 }, (_, index) =>
      makeEntry(`disk-${index + 1}`, `vol-${index + 1}`),
    );
    const volumes = entries.map((entry, index) =>
      makeVolume({ id: entry.volumeId, sizeGib: BigInt(index + 1) }),
    );

    const { user, rerender } = renderWithProviders(<VmStorageVolumesTable entries={entries} />, {
      apiFixtures: { volumes },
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

    rerender(<VmStorageVolumesTable entries={entries.slice(0, 5)} />);
    expect(screen.queryByRole('button', { name: /next/i })).not.toBeInTheDocument();

    rerender(<VmStorageVolumesTable entries={entries.slice(0, 4)} />);
    expect(screen.queryByRole('button', { name: /next/i })).not.toBeInTheDocument();
  });

  it('has no Actions column or copy control', () => {
    renderWithProviders(<VmStorageVolumesTable entries={[makeEntry('boot', 'vol-actions')]} />, {
      apiFixtures: { volumes: [makeVolume({ id: 'vol-actions' })] },
    });

    expect(screen.queryByRole('columnheader', { name: 'Actions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /copy/i })).not.toBeInTheDocument();
  });

  it('shows spec data, a suggested volume name and Registering for unregistered disks', () => {
    const onVolumeList = vi.fn();

    renderWithProviders(
      <VmStorageVolumesTable
        entries={[
          { diskKey: 'boot', sizeGib: 40, storageTier: 'fast' },
          { diskKey: 'disk-1', sizeGib: 100, storageTier: 'slow' },
        ]}
      />,
      { transportOverrides: { onVolumeList } },
    );

    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Disk 1' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-boot' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-disk-1' })).toBeInTheDocument();
    expect(screen.getByText('40 GiB')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getByText('fast')).toBeInTheDocument();
    expect(screen.getByText('slow')).toBeInTheDocument();
    expect(screen.getAllByText('Registering')).toHaveLength(2);
    expect(onVolumeList).not.toHaveBeenCalled();
  });
});
