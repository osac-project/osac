import { Route, Routes } from 'react-router-dom';
import { clone, create, fromJson } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  type Cluster,
  ClusterConditionSchema,
  ClusterConditionType,
  ClusterSchema,
  ClusterState,
  ClusterUpgradeHistoryEntrySchema,
  ClusterUpgradeState,
  type ClusterVersion,
  ClusterVersionReferenceSchema,
  ClusterVersionSchema,
  ClusterVersionState,
  Clusters,
  type ClustersUpdateRequest,
  ConditionStatus,
} from '@osac/types';

import { ClusterDetailsPage } from './ClusterDetailsPage';
import { useInvalidateServiceQueries } from '../../api/use-resource';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const currentVersion = create(ClusterVersionSchema, {
  id: 'current-version',
  metadata: { name: 'ocp-4-17', tenant: 'tenant-a', project: 'project-a' },
  spec: { version: '4.17.0', state: ClusterVersionState.ACTIVE, enabled: true },
});
const targetVersion = create(ClusterVersionSchema, {
  id: 'target-version',
  metadata: { name: 'ocp-4-18', tenant: 'tenant-a', project: 'project-a' },
  spec: { version: '4.18.0', state: ClusterVersionState.ACTIVE, enabled: true },
});
const upgradeGate = (status: ConditionStatus, message = '') =>
  create(ClusterConditionSchema, {
    type: ClusterConditionType.UPGRADE_ADMISSIBLE,
    status,
    message,
  });

const readyCluster = create(ClusterSchema, {
  id: 'cluster-1',
  metadata: { name: 'cluster-one', tenant: 'tenant-a', project: 'project-a' },
  spec: {
    version: { id: currentVersion.id, name: currentVersion.metadata?.name, project: 'project-a' },
    nodeSets: { workers: { size: 2 } },
  },
  status: {
    state: ClusterState.READY,
    observedVersion: '4.17.0',
    conditions: [upgradeGate(ConditionStatus.TRUE)],
    nodeSets: { workers: { size: 2, observedVersion: '4.17.0' } },
  },
});

const RefreshClusterButton = () => {
  const invalidateServiceQueries = useInvalidateServiceQueries();
  return <button onClick={() => void invalidateServiceQueries(Clusters)}>Refresh cluster</button>;
};

const renderPage = (
  cluster: Cluster,
  versions: ClusterVersion[],
  transportOverrides?: MockTransportOverrides,
) =>
  renderWithProviders(
    <>
      <RefreshClusterButton />
      <Routes>
        <Route path="/clusters/:clusterId" element={<ClusterDetailsPage />} />
      </Routes>
    </>,
    {
      routerEntries: ['/clusters/cluster-1'],
      apiFixtures: { clusters: [cluster], clusterVersions: versions, externalIpAttachments: [] },
      transportOverrides,
    },
  );

describe('ClusterDetailsPage upgrade availability', () => {
  it('keeps the loading header without obsolete tab placeholders, then shows all sections', async () => {
    renderPage(readyCluster, []);

    expect(screen.queryByRole('tablist')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Download kubeconfig' })).not.toBeInTheDocument();
    await screen.findByRole('heading', { name: 'cluster-one', level: 1 });
    expect(screen.getByRole('heading', { name: 'Networking', level: 2 })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Conditions', level: 2 })).toBeInTheDocument();
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument();
  });

  it('retains the not-found state without mounting detail actions', async () => {
    renderPage(create(ClusterSchema, { id: 'another-cluster' }), []);

    await screen.findByRole('heading', { name: 'Cluster not found' });
    expect(screen.getByRole('button', { name: 'Return to clusters' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Download kubeconfig' })).not.toBeInTheDocument();
  });

  it('retains load-error retry and renders the continuous page after recovery', async () => {
    let attempts = 0;
    const { user } = renderPage(readyCluster, [], {
      onClusterGet: () => {
        attempts += 1;
        if (attempts === 1) {
          throw new ConnectError('cluster unavailable', Code.Unavailable);
        }
        return { object: readyCluster };
      },
    });

    await screen.findByRole('heading', { name: 'Could not load cluster' });
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByRole('heading', { name: 'cluster-one' });
    expect(attempts).toBe(2);
    expect(screen.getByRole('heading', { name: 'Node sets' })).toBeInTheDocument();
  });

  it('offers the upgrade after resolving the configured version and catalog targets', async () => {
    renderPage(readyCluster, [currentVersion, targetVersion]);

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toBeEnabled(),
    );
    expect(screen.getByText('Upgrade available')).toBeInTheDocument();
    expect(screen.getByText('4.17.0')).toBeInTheDocument();
    expect(screen.queryByLabelText('Upgrade progress steps')).not.toBeInTheDocument();
  });

  it.each([ClusterUpgradeState.PENDING, ClusterUpgradeState.PROGRESSING])(
    'shows an ongoing upgrade for history state %s',
    async (state) => {
      const upgrading = clone(ClusterSchema, readyCluster);
      if (!upgrading.spec || !upgrading.status) {
        throw new Error('The cluster fixture needs spec and status');
      }
      upgrading.spec.version = create(ClusterVersionReferenceSchema, { id: targetVersion.id });
      upgrading.status.state = ClusterState.PROGRESSING;
      upgrading.status.conditions = [upgradeGate(ConditionStatus.FALSE)];
      upgrading.status.upgradeHistory = [
        create(ClusterUpgradeHistoryEntrySchema, {
          state,
          sourceVersion: '4.17.0',
          targetVersion: '4.18.0',
          message: 'Upgrade accepted and running',
        }),
      ];
      renderPage(upgrading, [currentVersion, targetVersion]);

      const label =
        state === ClusterUpgradeState.PENDING ? 'Upgrade pending' : 'Upgrade in progress';
      await waitFor(() => expect(screen.getByText(label)).toBeInTheDocument());
      expect(screen.getByText('4.17.0 → 4.18.0')).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toHaveAttribute(
        'aria-disabled',
        'true',
      );
      expect(screen.getByText('Upgrade accepted and running')).toBeInTheDocument();
      expect(screen.queryByLabelText('Upgrade progress steps')).not.toBeInTheDocument();
    },
  );

  it('shows the new observed version without a success status after an upgrade', async () => {
    const upgraded = clone(ClusterSchema, readyCluster);
    if (!upgraded.spec || !upgraded.status) {
      throw new Error('The cluster fixture needs spec and status');
    }
    upgraded.spec.version = create(ClusterVersionReferenceSchema, { id: targetVersion.id });
    upgraded.status.observedVersion = '4.18.0';
    upgraded.status.upgradeHistory = [
      create(ClusterUpgradeHistoryEntrySchema, {
        state: ClusterUpgradeState.SUCCEEDED,
        sourceVersion: '4.17.0',
        targetVersion: '4.18.0',
      }),
    ];
    renderPage(upgraded, [currentVersion, targetVersion]);

    expect(await screen.findByText('4.18.0')).toBeInTheDocument();
    expect(screen.queryByText('Upgrade succeeded')).not.toBeInTheDocument();
    expect(screen.queryByText('Upgrade in progress')).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Upgrade progress steps')).not.toBeInTheDocument();
  });

  it('shows whole-cluster upgrade progress and history', async () => {
    const upgrading = clone(ClusterSchema, readyCluster);
    if (!upgrading.status) {
      throw new Error('The cluster fixture needs status');
    }
    upgrading.status.conditions = [upgradeGate(ConditionStatus.FALSE)];
    upgrading.status.upgradeHistory = [
      create(ClusterUpgradeHistoryEntrySchema, {
        state: ClusterUpgradeState.PROGRESSING,
        sourceVersion: '4.17.0',
        targetVersion: '4.18.0',
        message: 'Workers are upgrading',
      }),
    ];
    renderPage(upgrading, [currentVersion, targetVersion]);

    await waitFor(() => expect(screen.getByText('Upgrade in progress')).toBeInTheDocument());
    expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
    expect(screen.queryByLabelText('Upgrade progress steps')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Upgrade history' })).toBeInTheDocument();
    expect(screen.getByText('Workers are upgrading')).toBeInTheDocument();
  });

  it('uses the newest whole-cluster attempt and shows all attempts in history', async () => {
    const upgrading = clone(ClusterSchema, readyCluster);
    if (!upgrading.status) {
      throw new Error('The cluster fixture needs status');
    }
    upgrading.status.upgradeHistory = [
      create(ClusterUpgradeHistoryEntrySchema, {
        state: ClusterUpgradeState.TIMED_OUT,
        targetVersion: '4.18.0',
        message: 'Latest cluster upgrade timed out',
      }),
      fromJson(
        ClusterUpgradeHistoryEntrySchema,
        {
          state: 'CLUSTER_UPGRADE_STATE_FAILED',
          targetVersion: '4.18.0',
          stateTransitionTime: '2023-11-14T22:13:20Z',
          message: 'Legacy upgrade outcome',
        },
        { ignoreUnknownFields: true },
      ),
      create(ClusterUpgradeHistoryEntrySchema, {
        state: ClusterUpgradeState.SUCCEEDED,
        sourceVersion: '4.17.0',
        targetVersion: '4.17.1',
        message: 'An older cluster upgrade succeeded',
      }),
    ];
    const { user } = renderPage(upgrading, [currentVersion, targetVersion]);

    expect(await screen.findByText('Upgrade timed out')).toBeInTheDocument();
    expect(screen.getByText('HyperShift may still complete the upgrade.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Upgrade history' }));
    const history = screen.getByRole('dialog', { name: 'Upgrade history' });
    expect(within(history).getAllByRole('row')).toHaveLength(4);
    expect(within(history).getByText('4.17.0 → 4.17.1')).toBeInTheDocument();
    const timedOutRow = within(history).getByRole('row', {
      name: /Latest cluster upgrade timed out/,
    });
    expect(within(timedOutRow).getByText('Timed out')).toBeInTheDocument();
    const legacyRow = within(history).getByRole('row', { name: /Legacy upgrade outcome/ });
    expect(within(legacyRow).getByText('Unknown')).toBeInTheDocument();
    expect(within(legacyRow).queryByText('Timed out')).not.toBeInTheDocument();
    expect(within(legacyRow).queryByRole('time')).not.toBeInTheDocument();
    expect(within(history).getByText('An older cluster upgrade succeeded')).toBeInTheDocument();
  });

  it('shows the latest server state after a timed-out attempt succeeds', async () => {
    let returnedCluster = clone(ClusterSchema, readyCluster);
    if (!returnedCluster.status) {
      throw new Error('The cluster fixture needs status');
    }
    returnedCluster.status.conditions = [upgradeGate(ConditionStatus.FALSE)];
    returnedCluster.status.upgradeHistory = [
      create(ClusterUpgradeHistoryEntrySchema, {
        state: ClusterUpgradeState.TIMED_OUT,
        sourceVersion: '4.17.0',
        targetVersion: '4.18.0',
        acceptedTime: create(TimestampSchema, { seconds: 1_700_000_000n }),
        stateTransitionTime: create(TimestampSchema, { seconds: 1_700_000_300n }),
        message: 'Still observing the control plane',
      }),
    ];
    const { user } = renderPage(returnedCluster, [currentVersion, targetVersion], {
      onClusterGet: () => ({ object: returnedCluster }),
    });

    await waitFor(() => expect(screen.getByText('Upgrade timed out')).toBeInTheDocument());
    expect(screen.getByText('HyperShift may still complete the upgrade.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
    const timeoutLabel = screen.getByText('Upgrade timed out').closest('.pf-v6-c-label');
    expect(timeoutLabel).toHaveClass('pf-m-compact');
    expect(timeoutLabel).toHaveClass('pf-m-warning');
    expect(screen.getByText('4.17.0 → 4.18.0')).toBeInTheDocument();
    expect(screen.queryByLabelText('Upgrade progress steps')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Upgrade history' }));
    expect(
      within(screen.getByRole('dialog', { name: 'Upgrade history' })).getByText('Timed out'),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole('dialog', { name: 'Upgrade history' })).getByText(
        'Still observing the control plane',
      ),
    ).toBeInTheDocument();
    expect(
      within(screen.getByRole('dialog', { name: 'Upgrade history' })).getAllByRole('time'),
    ).toHaveLength(1);

    returnedCluster = clone(ClusterSchema, returnedCluster);
    if (!returnedCluster.spec || !returnedCluster.status) {
      throw new Error('The cluster fixture needs spec and status');
    }
    returnedCluster.spec.version = create(ClusterVersionReferenceSchema, { id: targetVersion.id });
    returnedCluster.status.observedVersion = '4.18.0';
    returnedCluster.status.conditions = [upgradeGate(ConditionStatus.TRUE)];
    returnedCluster.status.upgradeHistory[0].state = ClusterUpgradeState.SUCCEEDED;
    returnedCluster.status.upgradeHistory[0].stateTransitionTime = create(TimestampSchema, {
      seconds: 1_700_000_600n,
    });
    returnedCluster.status.upgradeHistory[0].message = '';
    await user.click(screen.getByText('Refresh cluster'));

    await waitFor(() =>
      expect(
        within(screen.getByRole('dialog', { name: 'Upgrade history' })).getByText('Succeeded'),
      ).toBeInTheDocument(),
    );
    const history = within(screen.getByRole('dialog', { name: 'Upgrade history' }));
    expect(history.getAllByRole('row')).toHaveLength(2);
    expect(history.getByRole('row', { name: /4\.17\.0 → 4\.18\.0 Succeeded/ })).toBeInTheDocument();
    expect(screen.queryByText('Upgrade timed out')).not.toBeInTheDocument();
    expect(
      screen.queryByText('HyperShift may still complete the upgrade.'),
    ).not.toBeInTheDocument();
    expect(screen.queryByText('Still observing the control plane')).not.toBeInTheDocument();
    expect(screen.getByText('4.18.0')).toBeInTheDocument();
    expect(
      within(screen.getByRole('dialog', { name: 'Upgrade history' })).getAllByRole('time'),
    ).toHaveLength(2);
  });

  it('describes the catalog error on the disabled upgrade action', async () => {
    renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterVersionList: () => {
        throw new ConnectError('catalog unavailable', Code.Unavailable);
      },
    });

    expect(await screen.findByText('Could not load upgrade options.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });

  it('resolves by ID and offers server-visible targets across projects', async () => {
    const cluster = clone(ClusterSchema, readyCluster);
    const foreignConfigured = clone(ClusterVersionSchema, currentVersion);
    const foreignTarget = clone(ClusterVersionSchema, targetVersion);
    const crossProjectTarget = clone(ClusterVersionSchema, targetVersion);
    const sharedTarget = clone(ClusterVersionSchema, targetVersion);
    if (
      !foreignConfigured.metadata ||
      !foreignTarget.metadata ||
      !foreignTarget.spec ||
      !crossProjectTarget.metadata ||
      !sharedTarget.metadata
    ) {
      throw new Error('The fixtures need metadata');
    }
    foreignConfigured.id = 'foreign-current-version';
    foreignConfigured.metadata.tenant = 'tenant-b';
    foreignTarget.metadata.tenant = 'tenant-b';
    foreignTarget.spec.version = '4.20.0';
    crossProjectTarget.id = 'cross-project-target-version';
    crossProjectTarget.metadata.project = 'project-b';
    sharedTarget.id = 'shared-target-version';
    sharedTarget.metadata.tenant = 'shared';
    sharedTarget.metadata.name = 'ocp-4-19-shared';
    if (!sharedTarget.spec) {
      throw new Error('The shared version fixture needs a spec');
    }
    sharedTarget.spec.version = '4.19.0';
    const versions = [
      currentVersion,
      foreignConfigured,
      foreignTarget,
      crossProjectTarget,
      sharedTarget,
    ];
    let catalogFilter = '';
    const { user } = renderPage(cluster, versions, {
      onClusterVersionList: (request) => {
        catalogFilter = request.filter ?? '';
        return {
          items: versions.filter(
            (version) =>
              version.metadata?.tenant === cluster.metadata?.tenant ||
              version.metadata?.tenant === 'shared',
          ),
        };
      },
    });

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toBeEnabled(),
    );
    expect(catalogFilter).toBe('');
    await user.click(screen.getByRole('button', { name: 'Upgrade cluster' }));
    const dialog = screen.getByRole('dialog', { name: 'Upgrade cluster' });
    await user.click(within(dialog).getByLabelText(/^Target version/));
    expect(within(dialog).getByRole('option', { name: '4.19.0' })).toBeInTheDocument();
    expect(within(dialog).getByRole('option', { name: '4.18.0' })).toBeInTheDocument();
    expect(within(dialog).queryByRole('option', { name: '4.20.0' })).not.toBeInTheDocument();
  });

  it('uses the configured version returned by ID without a client tenant check', async () => {
    const cluster = clone(ClusterSchema, readyCluster);
    const foreignConfigured = clone(ClusterVersionSchema, currentVersion);
    if (!cluster.spec || !foreignConfigured.metadata) {
      throw new Error('The fixtures need spec and metadata');
    }
    foreignConfigured.id = 'foreign-current-version';
    foreignConfigured.metadata.tenant = 'tenant-b';
    cluster.spec.version = create(ClusterVersionReferenceSchema, {
      id: foreignConfigured.id,
      name: foreignConfigured.metadata.name,
      project: foreignConfigured.metadata.project,
    });
    renderPage(cluster, [foreignConfigured, targetVersion]);

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toBeEnabled(),
    );
  });

  it('disables an open dialog when refreshed admission closes before history changes', async () => {
    const blockedByServer = clone(ClusterSchema, readyCluster);
    if (!blockedByServer.status) {
      throw new Error('The cluster fixture needs status');
    }
    blockedByServer.status.conditions = [
      upgradeGate(ConditionStatus.FALSE, 'Waiting for workers to become ready.'),
    ];
    let returnedCluster = readyCluster;
    let updateCalls = 0;
    const { user } = renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterGet: () => ({ object: returnedCluster }),
      onClusterUpdate: () => {
        updateCalls += 1;
        return { object: returnedCluster };
      },
    });

    await user.click(await screen.findByRole('button', { name: 'Upgrade cluster' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Upgrade cluster' }));
    await user.click(dialog.getByLabelText(/^Target version/));
    await user.click(dialog.getByRole('option', { name: '4.18.0' }));
    const confirm = dialog.getByRole('button', { name: 'Upgrade cluster' });
    expect(confirm).toBeEnabled();

    returnedCluster = blockedByServer;
    await user.click(screen.getByText('Refresh cluster'));
    await waitFor(() => expect(confirm).toBeDisabled());
    expect(confirm).toHaveAccessibleDescription('Waiting for workers to become ready.');
    await user.click(confirm);
    expect(updateCalls).toBe(0);
  });

  it('keeps a stale submission rejection visible and refetches closed admission without retrying', async () => {
    const blockedByServer = clone(ClusterSchema, readyCluster);
    if (!blockedByServer.status) {
      throw new Error('The cluster fixture needs status');
    }
    blockedByServer.status.conditions = [
      upgradeGate(ConditionStatus.FALSE, 'Another upgrade is already active.'),
    ];
    let returnedCluster = readyCluster;
    let getCalls = 0;
    const requests: ClustersUpdateRequest[] = [];
    const { user } = renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterGet: () => {
        getCalls += 1;
        return { object: returnedCluster };
      },
      onClusterUpdate: (request) => {
        requests.push(request);
        returnedCluster = blockedByServer;
        throw new ConnectError('Upgrade admission denied by Fulfillment.', Code.FailedPrecondition);
      },
    });

    await user.click(await screen.findByRole('button', { name: 'Upgrade cluster' }));
    const dialog = within(screen.getByRole('dialog', { name: 'Upgrade cluster' }));
    await user.click(dialog.getByLabelText(/^Target version/));
    await user.click(dialog.getByRole('option', { name: '4.18.0' }));
    const confirm = dialog.getByRole('button', { name: 'Upgrade cluster' });
    await user.click(confirm);

    const error = await dialog.findByText('Upgrade admission denied by Fulfillment.');
    expect(error.closest('[role="alert"]')).not.toBeNull();
    await waitFor(() =>
      expect(confirm).toHaveAccessibleDescription('Another upgrade is already active.'),
    );
    expect(confirm).toBeDisabled();
    expect(getCalls).toBeGreaterThan(1);
    expect(requests).toHaveLength(1);
    expect(requests[0].updateMask?.paths).toEqual(['spec.version']);
  });

  it('clears cached details when a background read loses access', async () => {
    let hasAccess = true;
    const { user } = renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterGet: () => {
        if (!hasAccess) {
          throw new ConnectError('Cluster access denied.', Code.PermissionDenied);
        }
        return { object: readyCluster };
      },
    });

    await screen.findByRole('heading', { name: 'cluster-one', level: 1 });
    hasAccess = false;
    await user.click(screen.getByText('Refresh cluster'));
    await screen.findByRole('heading', { name: 'Could not load cluster' });
    expect(
      screen.queryByRole('heading', { name: 'cluster-one', level: 1 }),
    ).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Upgrade cluster' })).not.toBeInTheDocument();
  });

  it('preserves the rejection and blocks confirmation when its cluster refresh fails', async () => {
    const blockedByServer = clone(ClusterSchema, readyCluster);
    if (!blockedByServer.status) {
      throw new Error('The cluster fixture needs status');
    }
    blockedByServer.status.conditions = [
      upgradeGate(ConditionStatus.FALSE, 'Another upgrade is already active.'),
    ];
    let refreshFails = false;
    let returnedCluster = readyCluster;
    const requests: ClustersUpdateRequest[] = [];
    const { user } = renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterGet: () => {
        if (refreshFails) {
          throw new ConnectError('Cluster status is temporarily unavailable.', Code.Unavailable);
        }
        return { object: returnedCluster };
      },
      onClusterUpdate: (request) => {
        requests.push(request);
        refreshFails = true;
        throw new ConnectError('Upgrade admission denied by Fulfillment.', Code.FailedPrecondition);
      },
    });

    await user.click(await screen.findByRole('button', { name: 'Upgrade cluster' }));
    const modal = screen.getByRole('dialog', { name: 'Upgrade cluster' });
    const dialog = within(modal);
    await user.click(dialog.getByLabelText(/^Target version/));
    await user.click(dialog.getByRole('option', { name: '4.18.0' }));
    const confirm = dialog.getByRole('button', { name: 'Upgrade cluster' });
    await user.click(confirm);

    await waitFor(() =>
      expect(confirm).toHaveAccessibleDescription('Upgrade eligibility is unavailable.'),
    );
    expect(modal).toBeInTheDocument();
    expect(dialog.getByText('Upgrade admission denied by Fulfillment.')).toBeInTheDocument();
    expect(confirm).toBeDisabled();

    refreshFails = false;
    returnedCluster = blockedByServer;
    await user.click(screen.getByText('Refresh cluster'));
    await waitFor(() =>
      expect(confirm).toHaveAccessibleDescription('Another upgrade is already active.'),
    );
    expect(requests).toHaveLength(1);
    expect(dialog.getByText('Upgrade admission denied by Fulfillment.')).toBeInTheDocument();
    expect(confirm).toBeDisabled();
  });

  it('refreshes the real cluster detail after one accepted upgrade request', async () => {
    let returnedCluster = clone(ClusterSchema, readyCluster);
    let getCalls = 0;
    let updateRequest: ClustersUpdateRequest | undefined;
    const { user } = renderPage(readyCluster, [currentVersion, targetVersion], {
      onClusterGet: () => {
        getCalls += 1;
        return { object: returnedCluster };
      },
      onClusterUpdate: (request) => {
        updateRequest = request;
        returnedCluster = clone(ClusterSchema, returnedCluster);
        if (!returnedCluster.spec || !returnedCluster.status) {
          throw new Error('The cluster fixture needs spec and status');
        }
        returnedCluster.spec.version = create(ClusterVersionReferenceSchema, {
          id: targetVersion.id,
          name: targetVersion.metadata?.name,
          project: 'project-a',
        });
        returnedCluster.status.state = ClusterState.PROGRESSING;
        returnedCluster.status.conditions = [upgradeGate(ConditionStatus.FALSE)];
        returnedCluster.status.upgradeHistory = [
          create(ClusterUpgradeHistoryEntrySchema, {
            state: ClusterUpgradeState.PENDING,
            message: 'Waiting for the control plane',
          }),
        ];
        return { object: returnedCluster };
      },
    });

    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toBeEnabled(),
    );
    await user.click(screen.getByRole('button', { name: 'Upgrade cluster' }));
    const dialog = screen.getByRole('dialog', { name: 'Upgrade cluster' });
    await user.click(within(dialog).getByLabelText(/^Target version/));
    await user.click(within(dialog).getByRole('option', { name: '4.18.0' }));
    await user.click(within(dialog).getByRole('button', { name: 'Upgrade cluster' }));

    await waitFor(() => expect(updateRequest).toBeDefined());
    expect(updateRequest?.object?.spec?.version?.id).toBe(targetVersion.id);
    expect(updateRequest?.updateMask?.paths).toEqual(['spec.version']);
    await waitFor(() => expect(getCalls).toBeGreaterThan(1));
    await waitFor(() => expect(screen.getByText('Upgrade pending')).toBeInTheDocument());
    await waitFor(() =>
      expect(screen.queryByRole('dialog', { name: 'Upgrade cluster' })).not.toBeInTheDocument(),
    );
    expect(screen.getByRole('button', { name: 'Upgrade cluster' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });
});
