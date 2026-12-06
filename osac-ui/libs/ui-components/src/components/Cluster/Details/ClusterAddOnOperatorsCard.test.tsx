import { Route, Routes } from 'react-router-dom';
import { clone, create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { act, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  type AddOnOperator,
  AddOnOperatorInstallState,
  type AddOnOperatorReference,
  AddOnOperatorReferenceSchema,
  AddOnOperatorSchema,
  type AddOnOperatorStatus,
  AddOnOperatorStatusSchema,
  AddOnOperators,
  type Cluster,
  ClusterConditionSchema,
  ClusterConditionType,
  ClusterSchema,
  ConditionStatus,
} from '@osac/types';

import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';
import { ClusterDetailsPage } from '../ClusterDetailsPage';

const operator = create(AddOnOperatorSchema, {
  id: 'operator-1',
  metadata: { name: 'gpu-operator' },
  title: 'GPU Operator',
  description: 'Installs GPU workloads',
  minOcpVersion: '4.17',
  maxOcpVersion: '4.19',
  dependencies: [{ name: 'certificate-operator' }, { name: 'logging-operator' }],
  exclusions: [{ name: 'legacy-gpu' }],
});

const status = (state: AddOnOperatorInstallState, message = ''): AddOnOperatorStatus =>
  create(AddOnOperatorStatusSchema, { name: 'gpu-operator', state, message });

const clusterWith = (
  statuses: AddOnOperatorStatus[],
  references: AddOnOperatorReference[] = [
    create(AddOnOperatorReferenceSchema, { id: operator.id, name: 'gpu-operator' }),
  ],
): Cluster =>
  create(ClusterSchema, {
    id: 'cluster-1',
    metadata: { name: 'cluster-one' },
    spec: { addOnOperators: references },
    status: { addOnOperators: statuses },
  });

const renderPage = (
  cluster: Cluster,
  options: {
    operators?: AddOnOperator[];
    overrides?: MockTransportOverrides;
    queryClient?: QueryClient;
  } = {},
) => {
  const transport = createMockConnectTransport(
    { clusters: [cluster], addOnOperators: options.operators ?? [] },
    options.overrides,
  );
  const unary = vi.spyOn(transport, 'unary');
  const view = renderWithProviders(
    <Routes>
      <Route path="/clusters/:clusterId" element={<ClusterDetailsPage />} />
    </Routes>,
    { transport, routerEntries: ['/clusters/cluster-1'], queryClient: options.queryClient },
  );
  return { ...view, unary };
};

afterEach(() => vi.useRealTimers());

describe('cluster add-on operator outcomes', () => {
  it.each([
    [AddOnOperatorInstallState.PENDING, 'Pending'],
    [AddOnOperatorInstallState.INSTALLING, 'Installing'],
    [AddOnOperatorInstallState.INSTALLED, 'Installed'],
    [AddOnOperatorInstallState.FAILED, 'Failed'],
  ])('shows reported state %s with a text label and icon', async (state, label) => {
    renderPage(clusterWith([status(state)]));

    await screen.findByRole('heading', { name: 'gpu-operator', level: 3 });
    const row = screen.getByRole('article', { name: 'gpu-operator' });
    expect(within(row).getByText(label)).toBeInTheDocument();
    expect(row.querySelector('svg[aria-hidden="true"]')).not.toBeNull();
    expect(row.closest('.pf-v6-c-card')).toBeNull();
  });

  it('keeps the failure message with its operator and shows Degraded as a separate condition', async () => {
    const cluster = clusterWith([
      status(AddOnOperatorInstallState.FAILED, 'Subscription timed out'),
    ]);
    if (!cluster.status) {
      throw new Error('Expected cluster status');
    }
    cluster.status.conditions = [
      create(ClusterConditionSchema, {
        type: ClusterConditionType.DEGRADED,
        status: ConditionStatus.TRUE,
        reason: 'AddOnOperatorsFailed',
        message: 'Operator installation failed',
      }),
    ];
    renderPage(cluster, { operators: [operator] });

    await screen.findByRole('heading', { name: 'GPU Operator' });
    const row = screen.getByRole('article', { name: 'GPU Operator' });
    expect(within(row).getByText('Failed')).toBeInTheDocument();
    const alertTitle = within(row).getByRole('heading', {
      name: 'Danger alert: Operator installation failed',
    });
    expect(within(row).getByText('Subscription timed out')).toBeInTheDocument();
    expect(
      alertTitle.compareDocumentPosition(within(row).getByText('Installs GPU workloads')) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).toBeTruthy();
    const conditions = screen.getByRole('grid', { name: 'Cluster conditions' });
    expect(within(conditions).getByText('DEGRADED')).toBeInTheDocument();
    expect(within(conditions).getByText('Operator installation failed')).toBeInTheDocument();
    expect(row).not.toContainElement(conditions);
    expect(screen.getByRole('status')).toHaveTextContent(
      'gpu-operator: Failed. Subscription timed out',
    );
  });

  it('does not infer cluster health from an installed operator', async () => {
    const cluster = clusterWith([status(AddOnOperatorInstallState.INSTALLED)]);
    if (!cluster.status) {
      throw new Error('Expected cluster status');
    }
    cluster.status.conditions = [
      create(ClusterConditionSchema, {
        type: ClusterConditionType.DEGRADED,
        status: ConditionStatus.TRUE,
        reason: 'WorkerProvisioningFailed',
        message: 'Workers are unavailable',
      }),
    ];
    renderPage(cluster);

    await screen.findByRole('heading', { name: 'gpu-operator' });
    expect(screen.getByText('Installed')).toBeInTheDocument();
    const conditions = screen.getByRole('grid', { name: 'Cluster conditions' });
    expect(within(conditions).getByText('DEGRADED')).toBeInTheDocument();
    expect(within(conditions).getByText('Workers are unavailable')).toBeInTheDocument();
  });

  it('uses current public metadata only for a unique stored name match', async () => {
    const { unary } = renderPage(clusterWith([status(AddOnOperatorInstallState.INSTALLING)]), {
      operators: [operator],
    });

    await screen.findByRole('heading', { name: 'GPU Operator' });
    const row = screen.getByRole('article', { name: 'GPU Operator' });
    expect(screen.getByText('Installs GPU workloads')).toBeInTheDocument();
    expect(within(row).getAllByText('Includes:')).toHaveLength(1);
    expect(within(row).getByText('certificate-operator')).toBeInTheDocument();
    expect(within(row).getByText('logging-operator')).toBeInTheDocument();
    expect(within(row).queryByText(/OpenShift compatibility/)).not.toBeInTheDocument();
    expect(within(row).queryByText(/Excludes/)).not.toBeInTheDocument();
    expect(within(row).getByText('certificate-operator').closest('.pf-v6-c-label')).toHaveClass(
      'pf-m-purple',
    );
    expect(
      unary.mock.calls.filter(([method]) => method === AddOnOperators.method.get),
    ).toHaveLength(1);
    expect(unary.mock.calls.find(([method]) => method === AddOnOperators.method.get)?.[4]).toEqual({
      id: operator.id,
    });
  });

  it.each(['no matching reference', 'ambiguous name', 'name-only reference'])(
    'keeps stored status and skips metadata lookup for %s',
    async (scenario) => {
      const references =
        scenario === 'ambiguous name'
          ? [
              { id: 'operator-1', name: 'gpu-operator' },
              { id: 'operator-2', name: 'gpu-operator' },
            ]
          : scenario === 'name-only reference'
            ? [{ name: 'gpu-operator' }]
            : [{ id: 'operator-1', name: 'other-operator' }];
      const { unary } = renderPage(
        clusterWith(
          [status(AddOnOperatorInstallState.FAILED, 'Install failed')],
          references.map((reference) => create(AddOnOperatorReferenceSchema, reference)),
        ),
        { operators: [operator] },
      );

      await screen.findByRole('heading', { name: 'gpu-operator' });
      expect(screen.getByText('Install failed')).toBeInTheDocument();
      expect(screen.queryByText('GPU Operator')).not.toBeInTheDocument();
      expect(
        unary.mock.calls.filter(([method]) => method === AddOnOperators.method.get),
      ).toHaveLength(0);
    },
  );

  it('keeps historical status when current metadata is missing or unpublished', async () => {
    const { unary } = renderPage(clusterWith([status(AddOnOperatorInstallState.INSTALLED)]), {
      overrides: {
        onAddOnOperatorGet: () => {
          throw new ConnectError('not found', Code.NotFound);
        },
      },
    });

    await screen.findByRole('heading', { name: 'gpu-operator' });
    await waitFor(() =>
      expect(
        unary.mock.calls.filter(([method]) => method === AddOnOperators.method.get),
      ).toHaveLength(1),
    );
    expect(screen.getByText('Installed')).toBeInTheDocument();
    expect(screen.queryByText('Could not load operator details.')).not.toBeInTheDocument();
  });

  it('uses the stored name when the current operator record is unpublished', async () => {
    const unpublished = clone(AddOnOperatorSchema, operator);
    unpublished.published = false;
    const { unary } = renderPage(clusterWith([status(AddOnOperatorInstallState.INSTALLED)]), {
      operators: [unpublished],
    });

    await waitFor(() =>
      expect(
        unary.mock.calls.filter(([method]) => method === AddOnOperators.method.get),
      ).toHaveLength(1),
    );
    await waitFor(() =>
      expect(screen.queryByText('Loading operator details…')).not.toBeInTheDocument(),
    );
    expect(screen.getByRole('article', { name: 'gpu-operator' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'GPU Operator' })).not.toBeInTheDocument();
    expect(screen.queryByText('Installs GPU workloads')).not.toBeInTheDocument();
    expect(screen.getByText('Installed')).toBeInTheDocument();
  });

  it('uses the stored name while public metadata is loading and when no record is returned', async () => {
    let finishGet!: (value: { object?: AddOnOperator }) => void;
    renderPage(clusterWith([status(AddOnOperatorInstallState.PENDING)]), {
      overrides: {
        onAddOnOperatorGet: () =>
          new Promise((resolve) => {
            finishGet = resolve;
          }),
      },
    });

    await screen.findByText('Loading operator details…');
    expect(screen.getByRole('heading', { name: 'gpu-operator' })).toBeInTheDocument();
    expect(screen.getByText('Pending')).toBeInTheDocument();
    act(() => finishGet({}));
    await waitFor(() =>
      expect(screen.queryByText('Loading operator details…')).not.toBeInTheDocument(),
    );
    expect(screen.getByRole('heading', { name: 'gpu-operator' })).toBeInTheDocument();
  });

  it('distinguishes empty reported status from loading cluster data', async () => {
    let finishGet!: (value: { object: Cluster }) => void;
    renderPage(clusterWith([]), {
      overrides: {
        onClusterGet: () =>
          new Promise((resolve) => {
            finishGet = resolve;
          }),
      },
    });

    expect(screen.queryByText('No add-on operator status reported.')).not.toBeInTheDocument();
    await waitFor(() => expect(finishGet).toBeTypeOf('function'));
    act(() => finishGet({ object: clusterWith([]) }));
    expect(await screen.findByText('No add-on operator status reported.')).toBeInTheDocument();
  });

  it('keeps status visible while public details load and recovers from a read error', async () => {
    let attempts = 0;
    const { user } = renderPage(clusterWith([status(AddOnOperatorInstallState.INSTALLING)]), {
      overrides: {
        onAddOnOperatorGet: () => {
          attempts += 1;
          if (attempts === 1) {
            throw new ConnectError('metadata unavailable', Code.Unavailable);
          }
          return { object: operator };
        },
      },
    });

    await screen.findByText('Could not load operator details.');
    expect(screen.getByText('Installing')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'gpu-operator' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByRole('heading', { name: 'GPU Operator' });
    expect(attempts).toBe(2);
  });

  it('shows a cluster read error and retry before operator outcomes', async () => {
    let attempts = 0;
    const cluster = clusterWith([status(AddOnOperatorInstallState.PENDING)]);
    const { user } = renderPage(cluster, {
      overrides: {
        onClusterGet: () => {
          attempts += 1;
          if (attempts === 1) {
            throw new ConnectError('cluster unavailable', Code.Unavailable);
          }
          return { object: cluster };
        },
      },
    });

    await screen.findByRole('heading', { name: 'Could not load cluster' });
    expect(screen.queryByRole('heading', { name: 'Add-on operators' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByRole('heading', { name: 'gpu-operator' });
    expect(attempts).toBe(2);
  });

  it.each([
    [AddOnOperatorInstallState.INSTALLED, '', 'Installed'],
    [AddOnOperatorInstallState.FAILED, 'Install failed on retry', 'Failed'],
  ])(
    'announces a polled transition to %s once and keeps failure details',
    async (state, message, label) => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      let latest = clusterWith([status(AddOnOperatorInstallState.INSTALLING)]);
      let gets = 0;
      const queryClient = new QueryClient({
        defaultOptions: {
          queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: 10_000 },
        },
      });
      renderPage(latest, {
        queryClient,
        overrides: {
          onClusterGet: () => {
            gets += 1;
            return { object: latest };
          },
        },
      });
      await screen.findByRole('heading', { name: 'gpu-operator' });
      expect(screen.getByRole('status')).toHaveTextContent('');

      latest = clone(ClusterSchema, latest);
      if (!latest.status) {
        throw new Error('Expected cluster status');
      }
      latest.status.addOnOperators = [status(state, message)];
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });
      await waitFor(() => expect(screen.getByText(label)).toBeInTheDocument());
      expect(screen.getByRole('status')).toHaveTextContent(
        `gpu-operator: ${label}${message ? `. ${message}` : ''}`,
      );
      if (message) {
        expect(screen.getByText(message)).toBeInTheDocument();
      }

      const live = screen.getByRole('status');
      const changed = vi.fn();
      const observer = new MutationObserver(changed);
      observer.observe(live, { childList: true, characterData: true, subtree: true });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_000);
      });
      expect(gets).toBeGreaterThanOrEqual(3);
      expect(changed).not.toHaveBeenCalled();
      observer.disconnect();
      queryClient.clear();
    },
  );
});
