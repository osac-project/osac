import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import {
  Button,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Skeleton,
  ToolbarItem,
} from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { InnerScrollContainer, Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { ThProps } from '@patternfly/react-table';
import t_global_breakpoint_xl from '@patternfly/react-tokens/dist/esm/t_global_breakpoint_xl';
import { Link } from 'react-router-dom';
import type { GridMembership } from '../../api/clusters';
import { PaginatedTable } from '../../components/PaginatedTable';
import { RefreshButton } from '../../components/RefreshButton';
import { SimpleMenuActions } from '../../components/SimpleMenuActions';
import { EmptyListState } from '../../components/states/EmptyListState';
import { PageStateSection } from '../../components/states/PageStateSection';
import { StatusLabel } from '../../components/StatusLabel';
import { ToolbarSearch } from '../../components/ToolbarSearch';
import { TableSkeletonRows } from '../../components/TableSkeletonRows';
import { TableEmptyRow } from '../../components/TableEmptyRow';
import { OverflowList } from '../../components/OverflowList';
import { useConsoleSession } from '../../context/useConsoleSession';
import { useBackgroundWrites } from '../../notifications/useBackgroundWrites';
import { EMPTY_VALUE } from '../../utilities/format';
import type { MembershipChange } from './MembershipModal';
import { changeMembership, editCluster, editTarget, membershipTarget } from './changeMembership';
import { MembershipModal } from './MembershipModal';
import { EditClusterModal } from './EditClusterModal';
import { editText } from './editClusterText';
import { MissingLabel } from '../../components/MissingLabel';
import { ClusterSite } from './ClusterSite';
import { AddClusterButton } from './AddClusterButton';
import { AI_GRID_SUMMARY, gpuCount, membershipActions } from './clusterInfo';
import { clusterDetailsPath, useClusterPages } from './clusterPages';
import { ClusterStatusLabel } from './ClusterStatusLabel';
import { capacityText, configurationText, gpuCountText, gpuSharing } from './gpuText';
import { ClusterRolesList } from './ClusterRolesHelp';
import { roleOf } from './roles';
import { clusterId, observedLabels, type ClusterView } from './clusterView';
import { useClusterList, useFulfillmentClusters, useMembershipWrites } from './useClusters';

// Ported from krisv/ai-grid-cloud-provider-poc src/app/pages/clusters/ClustersPage.tsx at 62319b8.
// The PoC's columns, labels, and enroll flow, plus the console's Role and GPU columns (capacity and
// configuration, as provider-admin feedback asks: "4 nodes, 32 GPUs" and "H200, 8 GPUs/node"; the
// OpenShift version moved to the details page to make room), removal from AI grid, and a
// confirmation both ways. The columns sit under nested headers that match the details page's
// cards (UX review). Each name opens the cluster's details page. No Hub column: a cluster the hub
// hasn't accepted shows Not accepted in the cluster status's popover, and Add says why it's
// disabled (on the real backend the BFF derives that state from spec.hub_accepts_client,
// the backend's state). Site is the name a hub admin set (annotation ai-grid/site-name), with a
// warning when the coordinate annotations are wrong; Region is the cloud region ACM reports. Location
// label is the `location` label Add and Edit write, which nothing places or routes by; Edit also
// sets the role of a member without one. The status popover adds the ACM state behind Unknown (such
// as Importing) and the backend's message, which the PoC's three states don't have.

type Column = {
  /** The header under its group: Name, Status, Site, ... */
  label: string;
  /** The label on a phone, where the table stacks and the group headers are hidden. */
  dataLabel: string;
  /**
   * Hidden text before the label, for a header that repeats another's (Status twice): its sort
   * button's name then says which one, as the group header above it does on screen.
   */
  srPrefix?: string;
  sort: (a: ClusterView, b: ClusterView) => number;
  info?: ThProps['info'];
};

// Nested column headers (PatternFly), grouped the way the details page groups its cards: the
// cluster as the hub sees it, its AI grid membership, and its GPUs.
const columns: Column[] = [
  { label: 'Name', dataLabel: 'Cluster', sort: (a, b) => a.name.localeCompare(b.name) },
  {
    label: 'Status',
    dataLabel: 'Cluster status',
    srPrefix: 'Cluster',
    sort: (a, b) => a.status.localeCompare(b.status),
  },
  {
    label: 'Site',
    dataLabel: 'Site',
    sort: (a, b) => (a.siteName ?? '').localeCompare(b.siteName ?? ''),
  },
  { label: 'Region', dataLabel: 'Region', sort: (a, b) => (a.region ?? '').localeCompare(b.region ?? '') },
  {
    label: 'Status',
    dataLabel: 'AI grid status',
    srPrefix: 'AI grid',
    sort: (a, b) => membership(a).localeCompare(membership(b)),
  },
  {
    label: 'Location label',
    dataLabel: 'Location label',
    sort: (a, b) => (a.location ?? '').localeCompare(b.location ?? ''),
  },
  {
    label: 'Role',
    dataLabel: 'Role',
    sort: (a, b) => memberRole(a).localeCompare(memberRole(b)),
    info: {
      ariaLabel: 'About cluster roles',
      popover: <ClusterRolesList />,
      popoverProps: { 'aria-label': 'Cluster roles' },
    },
  },
  { label: 'Capacity', dataLabel: 'GPU capacity', sort: (a, b) => gpuTotal(a) - gpuTotal(b) },
  {
    label: 'Configuration',
    dataLabel: 'GPU configuration',
    sort: (a, b) => (gpuConfigurations(a)[0] ?? '').localeCompare(gpuConfigurations(b)[0] ?? ''),
  },
];

/**
 * The header groups over the columns, in order: each spans that many data columns.
 * From PatternFly's xl breakpoint up, a provider admin's Actions column is the last column of
 * AI grid, so that group spans one more. Below xl, Actions is the table's last column instead.
 */
const groups: { label: string; span: number; info?: ThProps['info'] }[] = [
  { label: 'Cluster', span: 4 },
  {
    label: 'AI grid',
    span: 3,
    info: {
      ariaLabel: 'About AI grid',
      popover: (
        <Content>
          <Content component="p">{AI_GRID_SUMMARY}</Content>
        </Content>
      ),
      popoverProps: { 'aria-label': 'AI grid' },
    },
  },
  {
    label: 'GPUs',
    span: 2,
    info: {
      ariaLabel: 'About GPUs',
      popover: (
        <DescriptionList isCompact>
          <DescriptionListGroup>
            <DescriptionListTerm>Capacity</DescriptionListTerm>
            <DescriptionListDescription>
              The GPU nodes and GPUs reported by the cluster. A GPU split into MIG devices counts once per device. When
              node details are not available, this is the GPU count from the cluster&apos;s capacity.
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>Configuration</DescriptionListTerm>
            <DescriptionListDescription>
              The GPU model, the GPUs per node, and how the GPUs are shared.
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      ),
      popoverProps: { headerContent: 'GPUs' },
    },
  },
];

/**
 * PatternFly's xl breakpoint. At that width and above, Actions stays in the AI grid group.
 * Below it, Actions is the last column and sticks to the right edge while the table scrolls
 * under it. A browser without matchMedia is compared to the same breakpoint in pixels.
 */
const XL_MEDIA = `(min-width: ${t_global_breakpoint_xl.value})`;
const XL_PX = Number.parseInt(t_global_breakpoint_xl.value, 10) * 16;

const viewportIsAtLeastXl = () => {
  const query = window.matchMedia?.(XL_MEDIA);
  return query ? query.matches : window.innerWidth >= XL_PX;
};

const useAtLeastXl = () => {
  const [matches, setMatches] = useState(() => viewportIsAtLeastXl());
  useEffect(() => {
    const query = window.matchMedia?.(XL_MEDIA);
    const update = () => setMatches(viewportIsAtLeastXl());
    if (query) {
      query.addEventListener('change', update);
      return () => query.removeEventListener('change', update);
    }
    window.addEventListener('resize', update);
    return () => window.removeEventListener('resize', update);
  }, []);
  return matches;
};

/** Each GPU configuration as one line: "NVIDIA L4, 1 GPU/node", with how it is shared. */
const gpuConfigurations = (c: ClusterView) =>
  (c.gpus?.configurations ?? []).map((g) =>
    [configurationText(g), gpuSharing(g.sharing, g.product)].filter(Boolean).join(', '),
  );

/** The GPUs to sort by: the inventory's, else the capacity's, -1 when the hub reports neither. */
const gpuTotal = (c: ClusterView) => c.gpus?.total ?? gpuCount(c) ?? -1;

/**
 * "4 nodes, 32 GPUs" from the inventory; without one, the capacity's count; "No GPUs" when the
 * capacity has none, and "Not reported" without a capacity, as the details page words the two.
 */
const gpuCapacity = (c: ClusterView) => {
  if (c.gpus) return capacityText(c.gpus);
  const n = gpuCount(c);
  if (n === undefined) return 'Not reported';
  return n ? gpuCountText(n) : 'No GPUs';
};

/** A member's provisioning, or nothing for a cluster outside AI grid (sorts first). */
const membership = (c: ClusterView) => (c.aiGridEnabled ? c.provisioningStatus : '');

/** A member's role label, '-' for a member without one, nothing outside AI grid (sorts first). */
const memberRole = (c: ClusterView) => (c.aiGridEnabled ? (roleOf(observedLabels(c))?.label ?? '-') : '');

export const ClustersPage: React.FC = () => {
  const { followWrite } = useBackgroundWrites();
  const { data: clusters, loaded, error, isFetching, refresh } = useClusterList();
  const writes = useMembershipWrites();
  const { user } = useConsoleSession();
  const fulfillment = useFulfillmentClusters();
  const { listPath, title, showSkeleton } = useClusterPages();
  const canManage = !!user?.isProviderAdmin;
  // Wide: Actions ends the AI grid group. Narrow: it is the table's last column, stuck to the right.
  const atLeastXl = useAtLeastXl();
  const actionsInGrid = canManage && atLeastXl;
  const [search, setSearch] = useState('');
  const [sortBy, setSortBy] = useState<{ index: number; direction: 'asc' | 'desc' }>({ index: 0, direction: 'asc' });
  const [change, setChange] = useState<MembershipChange>();
  // The AI grid cluster whose Edit dialog is open.
  const [editing, setEditing] = useState<ClusterView>();
  // Clusters as the backend returned them from Add, Remove or Edit, with their new labels (role and
  // location), shown in place of the listed ones until a reload started after the latest change
  // answers. A poll that answers in between can't bring back the row from before the change.
  const [confirmed, setConfirmed] = useState<Map<string, ClusterView>>(new Map());
  const lastReload = useRef(0);

  const rows = useMemo(() => {
    const term = search.toLowerCase();
    const compare = columns[sortBy.index].sort;
    return clusters
      .map((c) => confirmed.get(clusterId(c)) ?? c)
      .filter((c) => c.name.toLowerCase().includes(term))
      .sort((a, b) => (sortBy.direction === 'asc' ? compare(a, b) : compare(b, a)));
  }, [clusters, confirmed, search, sortBy]);

  /** Reloads the list; its answer includes every change so far, so it replaces the confirmed clusters. */
  const reload = () => {
    const id = ++lastReload.current;
    void refresh().then((ok) => {
      if (ok && id === lastReload.current) setConfirmed(new Map());
    });
  };

  /**
   * Adds the cluster to AI grid or removes it; throws for the modal to show. The notification center
   * says it was done and follows what the hub does next.
   */
  const applyChange = async (change: MembershipChange, membership?: GridMembership) => {
    const updated = await changeMembership(writes, change, membership, {
      reload: writes.loadCluster,
      onConflict: (current) => {
        if (current) {
          setChange((open) =>
            open && clusterId(open.cluster) === clusterId(current) ? { ...open, cluster: current } : open,
          );
        }
        reload();
      },
    });
    if (updated) setConfirmed((prev) => new Map(prev).set(clusterId(updated), updated));
    setChange(undefined);
    if (updated && !updated.registration) followWrite(membershipTarget(updated, membership));
    reload();
  };

  /**
   * Saves an AI grid cluster's edited labels; throws for the modal to show. The notification center
   * says they were saved, and follows the provisioning a role set starts.
   */
  const applyEdit = async (cluster: ClusterView, labels: Record<string, string>) => {
    const updated = await editCluster(writes, cluster, labels, {
      reload: writes.loadCluster,
      onConflict: (current) => {
        if (current) setEditing((open) => (open && clusterId(open) === clusterId(current) ? current : open));
        reload();
      },
    });
    if (updated) setConfirmed((prev) => new Map(prev).set(clusterId(updated), updated));
    setEditing(undefined);
    if (updated && !updated.registration) followWrite(editTarget(cluster, labels));
    reload();
  };

  const sortParams = (index: number): ThProps['sort'] => ({
    sortBy,
    onSort: (_event, i, direction) => setSortBy({ index: i, direction }),
    columnIndex: index,
  });

  // One Actions cell. Its column changes with the width; the add icon and the member menu do not.
  const actionsContent = (cluster: ClusterView) =>
    cluster.aiGridEnabled ? (
      <SimpleMenuActions
        testId={`cluster-actions-${cluster.name}`}
        ariaLabel={`Actions for ${cluster.name}`}
        dropdownItems={membershipActions(cluster, setChange, setEditing)}
      />
    ) : (
      <AddClusterButton cluster={cluster} onAdd={() => setChange({ cluster, join: true })} />
    );
  const actionsHeader = !canManage ? null : actionsInGrid ? (
    <Th isSubheader screenReaderText="Actions" hasRightBorder />
  ) : (
    <Th rowSpan={2} screenReaderText="Actions" isStickyColumn stickyMinWidth="3.5rem" hasLeftBorder />
  );
  const actionsCell = (content: React.ReactNode) =>
    actionsInGrid ? (
      <Td isActionCell hasRightBorder>
        {content}
      </Td>
    ) : (
      <Td isActionCell isStickyColumn stickyMinWidth="3.5rem" hasLeftBorder>
        {content}
      </Td>
    );

  const loadingActions = canManage ? actionsCell(<Skeleton shape="circle" width="1rem" />) : null;

  const body = () => {
    if (loaded && clusters.length === 0) {
      return (
        <EmptyListState
          title="No clusters"
          icon={CubesIcon}
          action={
            <Button variant="link" onClick={reload}>
              Refresh
            </Button>
          }
        >
          {fulfillment
            ? 'No MaaS spoke registrations are available in OSAC.'
            : 'To add clusters to the AI grid, first import them using Red Hat Advanced Cluster Management for Kubernetes.'}
        </EmptyListState>
      );
    }
    return (
      <>
        <PaginatedTable
          rows={rows}
          isLoading={!loaded}
          toolbar={
            <>
              <ToolbarSearch label="Filter clusters" placeholder="Filter by name" value={search} onChange={setSearch} />
              <ToolbarItem>
                <RefreshButton
                  onRefresh={reload}
                  isDisabled={!loaded}
                  isRefreshing={showSkeleton && loaded && isFetching}
                />
              </ToolbarItem>
            </>
          }
        >
          {(pageRows) => (
            // Below xl, Actions sticks to this container's right edge and the table scrolls under it.
            // At xl and above, Actions is inside the AI grid group and scrolls with the other columns.
            <InnerScrollContainer>
              <Table aria-label="AI grid clusters" data-testid="clusters-table">
                <Thead hasNestedHeader>
                  <Tr>
                    {groups.map((g, i) => (
                      <Th
                        key={g.label}
                        colSpan={g.label === 'AI grid' && actionsInGrid ? g.span + 1 : g.span}
                        info={g.info}
                        hasRightBorder={i < groups.length - 1}
                      >
                        {g.label}
                      </Th>
                    ))}
                    {canManage && !actionsInGrid && actionsHeader}
                  </Tr>
                  <Tr>
                    {columns.map((c, i) => (
                      <Fragment key={c.dataLabel}>
                        <Th
                          isSubheader
                          sort={sortParams(i)}
                          info={c.info}
                          modifier="wrap"
                          hasRightBorder={i === 3 || (i === 6 && !actionsInGrid)}
                        >
                          {c.srPrefix && <span className="pf-v6-screen-reader">{c.srPrefix} </span>}
                          {c.label}
                        </Th>
                        {/* At xl and above, Actions is the last column of AI grid, after Role. */}
                        {actionsInGrid && i === 6 && actionsHeader}
                      </Fragment>
                    ))}
                  </Tr>
                </Thead>
                <Tbody>
                  {!loaded ? (
                    <TableSkeletonRows>
                      {columns.map(({ dataLabel }, i) => (
                        <Fragment key={dataLabel}>
                          <Td dataLabel={dataLabel} hasRightBorder={i === 3 || (i === 6 && !actionsInGrid)}>
                            <Skeleton fontSize="md" width="75%" />
                          </Td>
                          {actionsInGrid && i === 6 && loadingActions}
                        </Fragment>
                      ))}
                      {!actionsInGrid && loadingActions}
                    </TableSkeletonRows>
                  ) : rows.length === 0 ? (
                    <TableEmptyRow
                      colSpan={columns.length + (canManage ? 1 : 0)}
                      body="Adjust your filters and try again."
                      onClear={() => setSearch('')}
                    />
                  ) : (
                    pageRows.map((c) => (
                      <Tr key={clusterId(c)}>
                        <Td dataLabel="Cluster">
                          <Link to={clusterDetailsPath(listPath, clusterId(c))}>{c.name}</Link>
                          {c.registration?.hubId && <Content component="small">Hub: {c.registration.hubId}</Content>}
                        </Td>
                        <Td dataLabel="Cluster status">
                          <ClusterStatusLabel cluster={c} />
                        </Td>
                        <Td dataLabel="Site">
                          <ClusterSite cluster={c} testId={`cluster-site-${c.name}`} />
                        </Td>
                        <Td dataLabel="Region" hasRightBorder>
                          {c.region ?? EMPTY_VALUE}
                        </Td>
                        <Td dataLabel="AI grid status">
                          {c.aiGridEnabled || (c.registration && !c.registration.observedLabels) ? (
                            <StatusLabel isCompact status={c.provisioningStatus} />
                          ) : (
                            EMPTY_VALUE
                          )}
                        </Td>
                        <Td dataLabel="Location label">{c.location ?? EMPTY_VALUE}</Td>
                        <Td dataLabel="Role" hasRightBorder={!actionsInGrid}>
                          {!c.aiGridEnabled
                            ? EMPTY_VALUE
                            : (roleOf(observedLabels(c))?.label ?? (
                                <MissingLabel testId={`missing-role-${c.name}`} reason={editText.noRole}>
                                  No role
                                </MissingLabel>
                              ))}
                        </Td>
                        {actionsInGrid && actionsCell(actionsContent(c))}
                        <Td dataLabel="GPU capacity" data-testid={`cluster-gpu-capacity-${c.name}`}>
                          {gpuCapacity(c)}
                        </Td>
                        <Td dataLabel="GPU configuration" data-testid={`cluster-gpu-models-${c.name}`}>
                          <OverflowList items={gpuConfigurations(c)} noun="GPU configurations" />
                        </Td>
                        {canManage && !actionsInGrid && actionsCell(actionsContent(c))}
                      </Tr>
                    ))
                  )}
                </Tbody>
              </Table>
            </InnerScrollContainer>
          )}
        </PaginatedTable>
      </>
    );
  };

  return (
    <>
      <PageStateSection
        title={title}
        description={
          fulfillment
            ? 'This view shows MaaS spokes registered in OSAC. Use the provider cluster source for first enrollment of unregistered clusters.'
            : 'Add OpenShift clusters to the AI grid, which connects them into a unified network to serve models and route traffic across locations. Assign each cluster a role to control whether they receive incoming requests or serve models.'
        }
        loaded={loaded}
        error={error}
        onRetry={reload}
        subject="Clusters"
        loadingLabel="Loading clusters"
        showWhileLoading={showSkeleton}
      >
        {body()}
      </PageStateSection>
      {change && (
        <MembershipModal
          {...change}
          onConfirm={(membership) => applyChange(change, membership)}
          onClose={() => setChange(undefined)}
        />
      )}
      {editing && (
        <EditClusterModal
          // A new dialog for another cluster; the same one keeps its state when a conflict reloads it.
          key={clusterId(editing)}
          cluster={editing}
          onConfirm={(labels) => applyEdit(editing, labels)}
          onClose={() => setEditing(undefined)}
        />
      )}
    </>
  );
};
