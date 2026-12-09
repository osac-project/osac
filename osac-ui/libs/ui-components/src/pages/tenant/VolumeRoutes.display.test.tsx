import { Route, Routes } from 'react-router-dom';
import { type JsonObject, fromJson } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { assert, beforeEach, describe, expect, it } from 'vitest';

import { VolumeSchema } from '@osac/types';

import { VolumeRoutes } from './VolumeRoutes';
import { renderWithProviders } from '../../test-utils/TestProviders';

interface VolumeDisplayCase {
  id: string;
  owner?: JsonObject;
  ownerType?: string;
  ownerName?: string;
}

const cases: VolumeDisplayCase[] = [
  {
    id: 'vm-volume',
    owner: { computeInstance: { id: 'vm-1', name: 'web-server' } },
    ownerType: 'Virtual Machine',
    ownerName: 'web-server',
  },
  {
    id: 'cluster-volume',
    owner: { cluster: { id: 'cluster-1', name: 'workload-cluster' } },
    ownerType: 'Cluster',
    ownerName: 'workload-cluster',
  },
  {
    id: 'vm-id-volume',
    owner: { computeInstance: { id: 'vm-2' } },
    ownerType: 'Virtual Machine',
    ownerName: 'vm-2',
  },
  {
    id: 'cluster-id-volume',
    owner: { cluster: { id: 'cluster-2' } },
    ownerType: 'Cluster',
    ownerName: 'cluster-2',
  },
  { id: 'standalone-volume' },
];

const renderAt = (path: string) =>
  renderWithProviders(
    <Routes>
      <Route path="/storage/volumes/*" element={<VolumeRoutes />} />
    </Routes>,
    {
      session: { role: 'tenant-user' },
      routerEntries: [path],
      apiFixtures: {
        volumes: cases.map(({ id, owner }) =>
          fromJson(VolumeSchema, {
            id,
            metadata: { name: id },
            spec: { storageTier: 'standard', sizeGib: '50', ...owner },
            status: { state: 'VOLUME_STATE_PENDING' },
          }),
        ),
      },
    },
  );

const expectOwnerDetails = (
  view: Pick<typeof screen, 'getByText' | 'queryByText'>,
  item: VolumeDisplayCase,
) => {
  if (item.ownerType) {
    expect(view.getByText('Owner Type').closest('dt')?.nextElementSibling?.textContent).toBe(
      item.ownerType,
    );
    expect(view.getByText('Owner').closest('dt')?.nextElementSibling?.textContent).toBe(
      item.ownerName,
    );
  } else {
    expect(view.queryByText('Owner Type')).not.toBeInTheDocument();
    expect(view.queryByText('Owner')).not.toBeInTheDocument();
  }
};

describe('Tenant volume ownership and state', () => {
  beforeEach(() => localStorage.clear());

  it('shows each List response owner and Pending state in the volume table', async () => {
    const { user } = renderAt('/storage/volumes');
    await user.click(await screen.findByRole('button', { name: 'List view' }));

    const table = within(await screen.findByRole('grid', { name: 'Volumes' }));
    for (const item of cases) {
      const row = within(await table.findByRole('row', { name: new RegExp(item.id) }));
      const cells = row.getAllByRole('cell');
      expect(cells.find((cell) => cell.dataset.label === 'Owner Type')?.textContent).toBe(
        item.ownerType ?? '—',
      );
      expect(cells.find((cell) => cell.dataset.label === 'Owner')?.textContent).toBe(
        item.ownerName ?? '—',
      );
      expect(row.getByText('Pending')).toBeInTheDocument();
    }
  });

  it('shows each List response owner and Pending state on the volume cards', async () => {
    renderAt('/storage/volumes');

    for (const item of cases) {
      const link = await screen.findByRole('link', { name: item.id });
      const card = link.closest<HTMLElement>('.pf-v6-c-card');
      assert(card, `Expected a card for ${item.id}`);
      const view = within(card);
      expectOwnerDetails(view, item);
      expect(view.getByText('Pending')).toBeInTheDocument();
    }
  });

  it.each(cases)('shows the Get response owner and Pending state for $id', async (item) => {
    renderAt(`/storage/volumes/${item.id}`);

    await screen.findByRole('heading', { name: item.id });
    expectOwnerDetails(screen, item);
    expect(screen.getByText('Pending')).toBeInTheDocument();
  });
});
