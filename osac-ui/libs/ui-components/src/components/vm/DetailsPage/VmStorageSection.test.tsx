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
    expect(await screen.findByRole('cell', { name: 'vol-1' })).toBeInTheDocument();
    expect(await screen.findByText('40 GiB')).toBeInTheDocument();
    expect(screen.getByText('Available')).toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Actions' })).not.toBeInTheDocument();
    expect(screen.getByRole('grid', { name: 'Virtual machine conditions' })).toBeInTheDocument();
    expect(screen.getAllByRole('separator')).toHaveLength(1);
  });

  it.each([
    ['VolumeRegistrationPending', 'Registering volumes…'],
    ['VolumeRegistrationFailed', 'Volume registration failed'],
    [undefined, 'No volumes registered.'],
  ])('shows the correct empty state for %s', (reason, title) => {
    renderWithProviders(
      <VmStorageSection
        vm={
          {
            status: {
              volumes: [],
              conditions: reason ? [makeCondition(reason)] : [],
            },
          } as unknown as ComputeInstance
        }
      />,
    );

    expect(screen.getByRole('heading', { name: 'Storage (0)' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: title })).toBeInTheDocument();
    expect(screen.queryByRole('grid', { name: 'Virtual machine volumes' })).not.toBeInTheDocument();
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
