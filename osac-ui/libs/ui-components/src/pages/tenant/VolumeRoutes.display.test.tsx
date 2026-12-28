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
  ownerHref?: string;
}

const cases: VolumeDisplayCase[] = [
  {
    id: 'vm-volume',
    owner: { computeInstance: { id: 'vm/1', name: 'web-server' } },
    ownerType: 'Virtual Machine',
    ownerName: 'web-server',
    ownerHref: '/vms/vm%2F1',
  },
  {
    id: 'cluster-volume',
    owner: { cluster: { id: 'cluster?1', name: 'workload-cluster' } },
    ownerType: 'Cluster',
    ownerName: 'workload-cluster',
    ownerHref: '/clusters/cluster%3F1',
  },
  {
    id: 'vm-id-volume',
    owner: { computeInstance: { id: 'vm-2' } },
    ownerType: 'Virtual Machine',
    ownerName: 'vm-2',
    ownerHref: '/vms/vm-2',
  },
  {
    id: 'cluster-id-volume',
    owner: { cluster: { id: 'cluster-2' } },
    ownerType: 'Cluster',
    ownerName: 'cluster-2',
    ownerHref: '/clusters/cluster-2',
  },
  {
    id: 'cluster-name-only-volume',
    owner: { cluster: { name: 'cluster-without-id' } },
    ownerType: 'Cluster',
    ownerName: 'cluster-without-id',
  },
  { id: 'standalone-volume' },
];

const renderAt = (path: string) =>
  renderWithProviders(
    <Routes>
      <Route path="/storage/volumes/*" element={<VolumeRoutes />} />
      <Route path="/vms/:id" element={<h1>Virtual machine destination</h1>} />
      <Route path="/clusters/:id" element={<h1>Cluster destination</h1>} />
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
  view: Pick<typeof screen, 'queryAllByRole'>,
  item: VolumeDisplayCase,
) => {
  const terms = view.queryAllByRole('term');
  expect(terms.map((term) => term.textContent)).not.toContain('Owner Type');
  const ownerTerms = terms.filter((term) => term.textContent === 'Owner');
  if (!item.ownerType) {
    expect(ownerTerms).toHaveLength(0);
    return;
  }

  expect(ownerTerms).toHaveLength(1);
  const description = ownerTerms[0]?.nextElementSibling;
  assert(description instanceof HTMLElement && description.matches('dd'));
  const owner = within(description);
  expect(owner.getByRole('img')).toHaveAccessibleName(item.ownerType);

  if (item.ownerHref) {
    const link = owner.getByRole('link');
    expect(link).toHaveAccessibleName(item.ownerName);
    expect(link).toHaveAttribute('href', item.ownerHref);
    expect(link.parentElement?.closest('a')).toBeNull();
  } else {
    expect(owner.queryByRole('link')).not.toBeInTheDocument();
    expect(description).toHaveTextContent(item.ownerName ?? '—');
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
      const ownerCell = row.getAllByRole('cell').find((cell) => cell.dataset.label === 'Owner');
      assert(ownerCell, 'Expected an Owner cell');
      const owner = within(ownerCell);

      if (item.ownerType) {
        expect(owner.getByRole('img')).toHaveAccessibleName(item.ownerType);
      } else {
        expect(owner.queryByRole('img')).not.toBeInTheDocument();
      }

      if (item.ownerHref) {
        const link = owner.getByRole('link');
        expect(link).toHaveAccessibleName(item.ownerName);
        expect(link).toHaveAttribute('href', item.ownerHref);
      } else {
        expect(owner.queryByRole('link')).not.toBeInTheDocument();
        expect(ownerCell).toHaveTextContent(item.ownerName ?? '—');
      }
      expect(row.getByText('Pending')).toBeInTheDocument();
    }
  });

  it('shows each List response owner and Pending state on the volume cards', async () => {
    renderAt('/storage/volumes');

    for (const item of cases) {
      const link = await screen.findByRole('link', { name: item.id });
      expect(link).toHaveAttribute('href', `/storage/volumes/${item.id}`);
      const card = link.closest<HTMLElement>('.pf-v6-c-card');
      assert(card, `Expected a card for ${item.id}`);
      const view = within(card);
      expectOwnerDetails(view, item);
      expect(view.getByText('Pending')).toBeInTheDocument();
    }
  });

  it.each([
    ['web-server', 'Virtual machine destination'],
    ['workload-cluster', 'Cluster destination'],
  ])(
    'follows the card owner link %s separately from the volume link',
    async (name, destination) => {
      const { user } = renderAt('/storage/volumes');

      await user.click(await screen.findByRole('link', { name }));

      expect(await screen.findByRole('heading', { name: destination })).toBeInTheDocument();
    },
  );

  it.each(cases)('shows the Get response owner and Pending state for $id', async (item) => {
    renderAt(`/storage/volumes/${item.id}`);

    await screen.findByRole('heading', { name: item.id });
    expectOwnerDetails(screen, item);
    expect(screen.getByText('Pending')).toBeInTheDocument();
  });
});
