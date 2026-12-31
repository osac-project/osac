import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  AddOnOperatorInstallState,
  ClusterSchema,
  Clusters,
  type ClustersListRequest,
} from '@osac/types';
import { AddOnOperatorSchema } from '@osac/types/private';
import { ClusterRoutes } from '@osac/ui-components/pages/tenant/ClusterRoutes';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import AddOnOperatorDetailsPage from './AddOnOperatorDetailsPage';

const renderDetails = (
  operator = create(AddOnOperatorSchema, {
    id: 'alpha',
    title: 'Operator alpha',
    description: 'An operator for clusters',
    minOcpVersion: '4.17',
    maxOcpVersion: '4.19',
    dependencies: [
      { id: 'dependency', name: 'Dependency' },
      { id: 'dependency-two', name: 'Second dependency' },
    ],
    exclusions: [
      { id: 'excluded', name: 'Excluded' },
      { id: 'excluded-two', name: 'Second exclusion' },
    ],
    published: false,
  }),
) =>
  renderWithProviders(
    <Routes>
      <Route
        path="/admin/infrastructure/add-on-operators/:operatorId"
        element={<AddOnOperatorDetailsPage />}
      />
    </Routes>,
    {
      routerEntries: ['/admin/infrastructure/add-on-operators/alpha'],
      apiFixtures: { privateAddOnOperators: [operator] },
    },
  );

describe('AddOnOperatorDetailsPage', () => {
  it('shows the operator contract and toggles publication from its button', async () => {
    const { user } = renderDetails();

    expect(await screen.findByRole('heading', { name: 'Operator alpha' })).toBeInTheDocument();
    expect(screen.getByText('An operator for clusters')).toBeInTheDocument();
    expect(screen.getByText('4.17')).toBeInTheDocument();
    expect(screen.getByText('4.19')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Add-on operators' })).toBeInTheDocument();
    expect(screen.queryByText('Name')).not.toBeInTheDocument();
    expect(screen.queryByText('ID')).not.toBeInTheDocument();
    for (const name of ['Dependency', 'Second dependency', 'Excluded', 'Second exclusion']) {
      expect(screen.getByText(name).closest('li')).toBeInTheDocument();
    }
    expect(screen.getByText('Status')).toBeInTheDocument();
    expect(screen.getByText('Unpublished')).toBeInTheDocument();
    const versions = screen.getByText('Status').closest('dl');
    const related = screen.getByText('Dependencies').closest('dl');
    expect(versions).toContainElement(screen.getByText('Minimum OpenShift version'));
    expect(versions).toContainElement(screen.getByText('Maximum OpenShift version'));
    expect(related).toContainElement(screen.getByText('Exclusions'));
    expect(versions).not.toBe(related);

    await user.click(screen.getByRole('button', { name: 'Publish Operator alpha' }));
    await waitFor(() => expect(screen.getByText('Live')).toBeInTheDocument());
    await user.click(screen.getByRole('button', { name: 'Unpublish Operator alpha' }));
    await waitFor(() => expect(screen.getByText('Unpublished')).toBeInTheDocument());
  });

  it('shows a usable not-found state', async () => {
    renderWithProviders(
      <Routes>
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={<AddOnOperatorDetailsPage />}
        />
      </Routes>,
      { routerEntries: ['/admin/infrastructure/add-on-operators/missing'] },
    );

    expect(
      await screen.findByRole('heading', { name: 'Add-on operator not found' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Return to add-on operators' })).toBeInTheDocument();
  });

  it('retries a failed detail request', async () => {
    const operator = create(AddOnOperatorSchema, { id: 'alpha', title: 'Operator alpha' });
    const get = vi.fn().mockImplementation(() => {
      if (get.mock.calls.length === 1) {
        throw new ConnectError('detail unavailable', Code.Unavailable);
      }
      return { object: operator };
    });
    const { user } = renderWithProviders(
      <Routes>
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={<AddOnOperatorDetailsPage />}
        />
      </Routes>,
      {
        routerEntries: ['/admin/infrastructure/add-on-operators/alpha'],
        transportOverrides: { onPrivateAddOnOperatorGet: get },
      },
    );

    expect(
      await screen.findByRole('heading', { name: 'Could not load add-on operator' }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('heading', { name: 'Operator alpha' })).toBeInTheDocument();
    expect(get).toHaveBeenCalledTimes(2);
  });
});

describe('Add-on operator cluster health', () => {
  const operator = create(AddOnOperatorSchema, {
    id: 'gpu-id',
    metadata: { name: 'gpu-operator' },
    title: 'GPU Operator',
  });
  const reason = 'Driver installation failed <worker unavailable>';
  const clusters = Array.from({ length: 11 }, (_, index) =>
    create(ClusterSchema, {
      id: `cluster-${index + 1}`,
      metadata: { name: `cluster-${index + 1}`, tenant: index === 10 ? 'tenant-b' : 'tenant-a' },
      spec: {
        addOnOperators: { items: [{ id: operator.id, name: operator.metadata?.name }] },
        catalogItem: { id: 'gpu-catalog', name: 'GPU catalog' },
      },
      status: {
        addOnOperators: [
          {
            name: 'gpu-operator',
            state:
              index === 10 ? AddOnOperatorInstallState.FAILED : AddOnOperatorInstallState.INSTALLED,
            message: index === 10 ? reason : '',
          },
        ],
      },
    }),
  );

  const renderFleet = (transportOverrides: MockTransportOverrides) =>
    renderWithProviders(
      <Routes>
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={<AddOnOperatorDetailsPage />}
        />
        <Route path="/clusters/*" element={<ClusterRoutes />} />
      </Routes>,
      {
        routerEntries: ['/admin/infrastructure/add-on-operators/gpu-id'],
        apiFixtures: { privateAddOnOperators: [operator] },
        transportOverrides,
      },
    );

  it('uses authorized totals and opens a later failed row and its read-only cluster detail', async () => {
    const list = vi.fn(({ filter, limit, offset = 0 }: ClustersListRequest) => {
      if (!filter?.includes('this.spec.add_on_operators.items.exists(ref, ref.id == "gpu-id"')) {
        throw new ConnectError('missing fleet filter', Code.InvalidArgument);
      }
      const state = filter.match(/status.state == (\d)/)?.[1];
      const matching = state
        ? clusters.filter((cluster) => cluster.status?.addOnOperators[0]?.state === Number(state))
        : clusters;
      return {
        items: matching.slice(offset, offset + (limit ?? matching.length)),
        total: matching.length,
      };
    });
    const get = vi.fn(({ id }: { id: string }) => ({
      object: clusters.find((cluster) => cluster.id === id),
    }));
    const { user } = renderFleet({ onClusterList: list, onClusterGet: get });

    const tab = await screen.findByRole('tab', { name: 'Cluster health' });
    expect(list).not.toHaveBeenCalled();
    tab.focus();
    await user.keyboard('{Enter}');

    expect(
      await screen.findByRole('table', { name: 'Clusters using GPU Operator' }),
    ).toBeInTheDocument();
    expect(await screen.findByText('1 Failed')).toBeInTheDocument();
    expect(screen.getByText('10 Installed')).toBeInTheDocument();
    expect(screen.getByText(/11 clusters/)).toBeInTheDocument();
    expect(
      list.mock.calls.filter(([req]) => req.limit === 0 && !req.filter?.includes('status.state')),
    ).toHaveLength(0);
    expect(screen.queryByRole('link', { name: 'cluster-11' })).not.toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: 'Publish GPU Operator' })).toHaveLength(1);
    expect(
      list.mock.calls.some(
        ([req]) =>
          req.limit === 0 &&
          req.filter?.includes('status.name == "gpu-operator" && status.state == 4'),
      ),
    ).toBe(true);

    await user.click(screen.getByRole('button', { name: /next page/i }));
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ limit: 10, offset: 10 }));
    const row = await screen.findByRole('row', { name: /cluster-11/ });
    expect(within(row).getByText('tenant-b')).toBeInTheDocument();
    expect(within(row).getByText('GPU catalog')).toBeInTheDocument();
    expect(within(row).getByText('Failed')).toBeInTheDocument();
    expect(within(row).getByText('Not reported')).toBeInTheDocument();
    const disclosure = within(row).getByRole('button', {
      name: 'Installation failure for cluster-11',
    });
    expect(disclosure).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getByText(reason)).not.toBeVisible();
    disclosure.focus();
    await user.keyboard(' ');
    expect(disclosure).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByText(reason)).toBeVisible();

    await user.click(within(row).getByRole('link', { name: 'cluster-11' }));
    expect(
      await screen.findByRole('heading', { name: 'cluster-11', level: 1 }),
    ).toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Add-on operators' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Add-on operators' })).toHaveAttribute(
      'href',
      '/admin/infrastructure/add-on-operators',
    );
    expect(screen.getByText(reason)).toBeVisible();
    expect(get).toHaveBeenCalledWith(expect.objectContaining({ id: 'cluster-11' }));
    expect(screen.queryByRole('button', { name: 'Download kubeconfig' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Upgrade' })).not.toBeInTheDocument();
  });

  it('does not issue cluster list or count requests when the server denies access', async () => {
    const list = vi.fn();
    const { user } = renderFleet({
      onClusterList: list,
      onSelfSubjectAccessReview: (request) => ({
        object: { status: { allowed: request.object?.spec?.service !== Clusters.typeName } },
      }),
    });
    await user.click(await screen.findByRole('tab', { name: 'Cluster health' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Unauthorized');
    expect(list).not.toHaveBeenCalled();
  });

  it('announces failures and retries instead of presenting them as an empty fleet', async () => {
    let release = () => {};
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const list = vi.fn(async () => {
      if (list.mock.calls.length === 1) {
        await pending;
        throw new ConnectError('fleet unavailable', Code.Unavailable);
      }
      return { items: [], total: 0 };
    });
    const { user } = renderFleet({ onClusterList: list });
    await user.click(await screen.findByRole('tab', { name: 'Cluster health' }));
    expect(await screen.findByRole('progressbar')).toBeInTheDocument();
    act(release);
    expect(await screen.findByRole('alert')).toHaveTextContent('fleet unavailable');
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(
      await screen.findByRole('heading', { name: 'No clusters use this operator' }),
    ).toBeInTheDocument();
  });
});
