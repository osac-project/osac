import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { ComputeInstance, ComputeInstanceCondition, Volume } from '@osac/types';
import { ComputeInstanceConditionType, ConditionStatus, VolumeState } from '@osac/types';

import VmStorageSection from './VmStorageSection';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const makeCondition = (reason: string): ComputeInstanceCondition =>
  ({
    type: ComputeInstanceConditionType.PROVISIONED,
    status: ConditionStatus.FALSE,
    reason,
  }) as ComputeInstanceCondition;

const makeVolume = (id: string, sizeGib: bigint): Volume =>
  ({
    id,
    metadata: { name: `ci-${id}` },
    spec: { sizeGib, storageTier: 'fast' },
    status: { state: VolumeState.AVAILABLE },
  }) as Volume;

describe('VmStorageSection', () => {
  it('renders the counted title and the registered volume table', async () => {
    const vm = {
      status: {
        volumes: [{ diskKey: 'boot', volumeId: 'vol-1' }],
        conditions: [
          {
            type: ComputeInstanceConditionType.READY,
            status: ConditionStatus.TRUE,
            reason: 'AsExpected',
            message: 'The virtual machine is ready.',
          },
        ],
      },
    } as ComputeInstance;

    renderWithProviders(<VmStorageSection vm={vm} />, {
      apiFixtures: { volumes: [makeVolume('vol-1', 40n)] },
    });

    expect(screen.getByRole('heading', { name: 'Storage (1)' })).toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(await screen.findByRole('cell', { name: 'ci-vol-1' })).toBeInTheDocument();
    expect(screen.getByText('40 GiB')).toBeInTheDocument();
    expect(screen.queryByText('Boot disk size')).not.toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine conditions' })).toBeInTheDocument();
    expect(screen.getAllByRole('separator')).toHaveLength(1);
  });

  it('shows spec disks with suggested names right after creation, before status reports volumes', () => {
    const vm = {
      id: '42',
      spec: {
        bootDisk: { sizeGib: 40, storageTier: { id: '1', name: 'fast' } },
        additionalDisks: { items: [{ sizeGib: 100, storageTier: { id: '2', name: 'slow' } }] },
      },
      status: {
        volumes: [],
        conditions: [makeCondition('VolumeRegistrationPending')],
      },
    } as unknown as ComputeInstance;

    renderWithProviders(<VmStorageSection vm={vm} />);

    expect(screen.getByRole('heading', { name: 'Storage (2)' })).toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: /^Boot disk$/ })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Disk 1' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-boot' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'ci-42-disk-1' })).toBeInTheDocument();
    expect(screen.getByText('40 GiB')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getAllByText('Registering')).toHaveLength(2);
    expect(screen.queryByText('Registering volumes…')).not.toBeInTheDocument();
  });

  it('renders the storage table when no disks are declared', () => {
    renderWithProviders(
      <VmStorageSection
        vm={
          {
            status: {
              volumes: [],
              conditions: [makeCondition('VolumeRegistrationPending')],
            },
          } as unknown as ComputeInstance
        }
      />,
    );

    expect(screen.getByRole('heading', { name: 'Storage (0)' })).toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine volumes' })).toBeInTheDocument();
    expect(screen.queryByText('Registering volumes…')).not.toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine conditions' })).toBeInTheDocument();
  });

  it('explains the disk lifecycle in the Storage help', async () => {
    const { user } = renderWithProviders(
      <VmStorageSection
        vm={{ status: { volumes: [], conditions: [] } } as unknown as ComputeInstance}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Storage help' }));
    expect(
      await screen.findByText(
        'Disks come from virtual machine create, including optional additional disks. You cannot add disks on this page after create. Attached disks are deleted with the virtual machine.',
      ),
    ).toBeInTheDocument();
  });

  it('keeps the conditions table when volumes are present', () => {
    renderWithProviders(
      <VmStorageSection
        vm={
          {
            status: {
              volumes: [{ diskKey: 'boot', volumeId: 'vol-1' }],
              conditions: [
                {
                  type: ComputeInstanceConditionType.READY,
                  status: ConditionStatus.TRUE,
                  reason: 'AsExpected',
                  message: 'The virtual machine is ready.',
                },
              ],
            },
          } as unknown as ComputeInstance
        }
      />,
      { apiFixtures: { volumes: [makeVolume('vol-1', 40n)] } },
    );

    expect(screen.getByRole('heading', { name: 'Conditions' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'READY' })).toBeInTheDocument();
  });
});
