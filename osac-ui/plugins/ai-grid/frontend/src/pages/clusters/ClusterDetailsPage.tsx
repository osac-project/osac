import { useRef, useState } from 'react';
import {
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Card,
  CardBody,
  Content,
  Flex,
  Grid,
  GridItem,
  List,
  ListItem,
  Stack,
  Tooltip,
} from '@patternfly/react-core';
import { ExternalLinkAltIcon, PlusCircleIcon } from '@patternfly/react-icons';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import { Link, Navigate, useLocation, useParams } from 'react-router-dom';
import type { GridMembership } from '../../api/clusters';
import type { ClusterGPUs, GPUNode } from '../../gen/ai_grid/v1/managed_cluster_type_pb';
import { DetailsList } from '../../components/DetailsList';
import { DetailsSection } from '../../components/DetailsSection';
import { TableRowTitleDescription } from '../../components/TableRowTitleDescription';
import { PageStateSection } from '../../components/states/PageStateSection';
import { RelativeTime } from '../../components/RelativeTime';
import { SimpleMenuActions } from '../../components/SimpleMenuActions';
import { StatusLabel } from '../../components/StatusLabel';
import { clusterDetailsPath, fulfillmentClusterSearch, useClusterPages } from './clusterPages';
import { useConsoleSession } from '../../context/useConsoleSession';
import { useBackgroundWrites } from '../../notifications/useBackgroundWrites';
import { EMPTY_VALUE } from '../../utilities/format';
import { formatCores, formatGiB } from '../../utilities/quantity';
import { AI_GRID_SUMMARY, addText, cannotAddReason, gpuCount, membershipActions, unavailableText } from './clusterInfo';
import {
  capacityText,
  configurationText,
  gpuArchitecture,
  gpuCountText,
  gpuMemory,
  gpuModel,
  gpuSharing,
} from './gpuText';
import type { MembershipChange } from './MembershipModal';
import { MembershipModal } from './MembershipModal';
import { changeMembership, editCluster, editTarget, membershipTarget } from './changeMembership';
import { EditClusterModal } from './EditClusterModal';
import { editText } from './editClusterText';
import { MissingLabel } from '../../components/MissingLabel';
import { ClusterRoleName } from './ClusterRolesHelp';
import { roleOf } from './roles';
import { clusterId, observedLabels, type ClusterView } from './clusterView';
import { useCluster, useMembershipWrites } from './useClusters';
import { ClusterSite } from './ClusterSite';
import { PositionHelp } from './PositionHelp';
import ClusterRegistrationStatus from './ClusterRegistrationStatus';

/** "68 cores, 65 allocatable", or only the capacity when the hub reports no allocatable value. */
const withAllocatable = (capacity?: string, allocatable?: string) =>
  capacity && allocatable && capacity !== allocatable ? `${capacity}, ${allocatable} allocatable` : capacity;

/** Add to AI grid on the cluster page, with the list's plus icon. Disabled with the same reason as that button. */
const AddToGridButton: React.FC<{ cluster: ClusterView; onAdd: () => void }> = ({ cluster, onAdd }) => {
  const reason = cannotAddReason(cluster);
  const button = (
    <Button
      variant="primary"
      icon={<PlusCircleIcon />}
      isAriaDisabled={!!reason}
      onClick={() => {
        if (!reason) onAdd();
      }}
    >
      {addText.action}
    </Button>
  );
  return reason ? <Tooltip content={reason}>{button}</Tooltip> : button;
};

const aiGridItems = (c: ClusterView) => {
  const role = roleOf(observedLabels(c));
  return [
    {
      term: 'Status',
      value: <StatusLabel isCompact status={c.aiGridEnabled ? c.provisioningStatus : 'Not added'} />,
      'data-testid': 'cluster-membership',
    },
    ...(c.registration ? [] : [{ term: 'Location label', value: c.location }]),
    {
      term: 'Role',
      value: !c.aiGridEnabled ? undefined : role ? (
        <ClusterRoleName role={role} />
      ) : (
        <MissingLabel testId="missing-role" reason={editText.noRole}>
          No role
        </MissingLabel>
      ),
    },
  ];
};

/**
 * The status tooltip: "Hub connection: Importing. <the hub's message>", either part when it is all
 * there is; for Unavailable, what that means first.
 */
const hubConnection = (c: ClusterView) => {
  const detail = [c.state && `${c.state}.`, c.statusMessage].filter(Boolean).join(' ');
  const connection = detail ? `Hub connection: ${detail}` : undefined;
  return c.status === 'Unavailable' ? [unavailableText, connection].filter(Boolean).join(' ') : connection;
};

/**
 * The cluster as the hub sees it, its connection first, as the peer of the AI grid card's status.
 * ACM sets the OpenShift version only on OpenShift clusters (the version.openshift.io claim), so
 * another product, such as EKS, has no such row rather than an empty one.
 */
const clusterItems = (c: ClusterView) => [
  {
    term: 'Status',
    value: <StatusLabel isCompact status={c.status} reason={hubConnection(c)} />,
    'data-testid': 'cluster-status',
  },
  { term: 'Site', value: <ClusterSite cluster={c} testId="cluster-site" /> },
  { term: 'Region', value: c.region },
  { term: 'Map position', value: <MapPosition cluster={c} />, 'data-testid': 'cluster-map-position' },
  ...(c.openshiftVersion ? [{ term: 'OpenShift version', value: c.openshiftVersion }] : []),
  { term: 'Kubernetes version', value: c.kubernetesVersion },
  { term: 'Platform', value: c.platform },
  { term: 'Product', value: c.product },
  { term: 'Added to the hub', value: c.creationTimestamp && <RelativeTime time={c.creationTimestamp} /> },
];

/**
 * Where the map puts the cluster: its coordinates, or the page's empty value when it has none. The
 * help icon beside it says where they come from, or how a hub admin sets them.
 */
const MapPosition: React.FC<{ cluster: ClusterView }> = ({ cluster: c }) => (
  <span>
    {c.latitude === undefined || c.longitude === undefined ? EMPTY_VALUE : `${c.latitude}, ${c.longitude}`}{' '}
    <PositionHelp cluster={c} />
  </span>
);

/** Each distinct value once, in order. */
const distinct = (values: (string | undefined)[]) => [...new Set(values.filter((v): v is string => !!v))];

/**
 * The GPUs Kubernetes can give to pods (the hub's nvidia.com/gpu capacity), with the GPU Feature
 * Discovery count beside it when the two differ: time-slicing and MPS count each GPU once per
 * replica, so 2 GPUs time-sliced ×4 are 8 schedulable. Without that note the Capacity card and the
 * GPUs card would show two numbers for one cluster with nothing to say which is which (review).
 *
 * Under the GPU Operator's MIG strategy mixed, the device plugin advertises MIG slices as
 * nvidia.com/mig-<profile>, and nvidia.com/gpu counts only the GPUs without MIG, so the row says
 * the slices aren't counted. Wording only: the console doesn't count them (review).
 */
const schedulableGPUs = (c: ClusterView) => {
  const schedulable = gpuCount(c);
  const gpus = c.gpus;
  if (schedulable === undefined || !gpus) return schedulable;
  const mixedMIG = gpus.configurations.some((g) => g.sharing?.migStrategy === 'mixed');
  const notes: string[] = [];
  if (gpus.total !== schedulable) {
    notes.push(gpuCountText(gpus.total));
    // How the GPUs are shared, only when every configuration shares them the same way: a cluster
    // that mixes unshared and time-sliced GPUs gets the count alone. Worded as the list words it
    // ("Time-sliced ×4", "MPS ×2"). Left out under mixed MIG, whose note says more.
    const sharing = new Set(gpus.configurations.map((g) => gpuSharing(g.sharing, g.product)));
    const [how] = sharing;
    if (sharing.size === 1 && how && !mixedMIG) notes.push(how);
  }
  if (mixedMIG) notes.push('MIG slices not counted');
  return notes.length ? `${schedulable} (${notes.join(', ')})` : schedulable;
};

const capacityItems = (c: ClusterView) => {
  const cap = c.capacity ?? {};
  const alloc = c.allocatable ?? {};
  return [
    { term: 'CPU', value: withAllocatable(formatCores(cap.cpu), formatCores(alloc.cpu)) },
    { term: 'Memory', value: withAllocatable(formatGiB(cap.memory), formatGiB(alloc.memory)) },
    { term: 'Schedulable GPUs', value: schedulableGPUs(c), 'data-testid': 'cluster-gpus' },
  ];
};

const gpuItems = (g: ClusterGPUs) => [
  { term: 'Capacity', value: capacityText(g), 'data-testid': 'cluster-gpu-capacity' },
  {
    term: g.configurations.length === 1 ? 'Configuration' : 'Configurations',
    value: (
      <List isPlain data-testid="cluster-gpu-configurations">
        {g.configurations.map((c, i) => (
          // Everything that tells two configurations apart, and the index for two the backend
          // sent alike.
          <ListItem
            key={[
              c.vendor,
              c.product,
              c.memoryMib,
              c.gpusPerNode,
              c.sharing?.strategy,
              c.sharing?.replicas,
              c.sharing?.migStrategy,
              i,
            ].join('|')}
          >
            {[
              configurationText(c),
              gpuMemory(c.memoryMib) && `${gpuMemory(c.memoryMib)} each`,
              gpuSharing(c.sharing, c.product),
              // Capacity gives the nodes in all; only a mixed cluster needs each configuration's.
              g.configurations.length > 1 && `${c.nodeCount} ${c.nodeCount === 1 ? 'node' : 'nodes'}`,
            ]
              .filter(Boolean)
              .join(', ')}
          </ListItem>
        ))}
      </List>
    ),
  },
  { term: 'Manufacturer', value: distinct(g.nodes.map((n) => n.vendor)).join(', ') },
  {
    term: 'Architecture',
    value: distinct(g.nodes.map((n) => gpuArchitecture(n.family))).join(', ') || undefined,
  },
  {
    term: 'Driver',
    value: distinct(g.nodes.map((n) => driverText(n.driverVersion, n.cudaRuntimeVersion))).join(', ') || undefined,
  },
];

/** "580.105.08 (CUDA 13.0)", or whichever of the two the node reports. */
const driverText = (driver?: string, cuda?: string) =>
  driver && cuda ? `${driver} (CUDA ${cuda})` : driver || (cuda && `CUDA ${cuda}`) || undefined;

/** "Hopper (9.0)": the architecture with its compute capability, or whichever the node reports. */
const architectureText = (family?: string, compute?: string) => {
  const name = gpuArchitecture(family);
  if (name && compute) return `${name} (${compute})`;
  return name ?? compute;
};

/**
 * One row per GPU node: its name with the instance type under it, the model and its count,
 * memory, architecture, driver, sharing and readiness.
 */
const GPUNodesTable: React.FC<{ nodes: GPUNode[] }> = ({ nodes }) => (
  <Table aria-label="GPU nodes" variant="compact" data-testid="cluster-gpu-nodes">
    <Thead>
      <Tr>
        <Th width={25} modifier="wrap">
          Node
        </Th>
        <Th modifier="wrap">Model</Th>
        <Th modifier="wrap">GPUs</Th>
        <Th modifier="wrap">Memory</Th>
        <Th modifier="wrap">Architecture</Th>
        <Th modifier="wrap">Driver</Th>
        <Th modifier="wrap">Sharing</Th>
        <Th modifier="wrap">Status</Th>
      </Tr>
    </Thead>
    <Tbody>
      {nodes.map((n) => (
        <Tr key={n.name}>
          <Td dataLabel="Node" modifier="breakWord">
            <TableRowTitleDescription
              title={n.name}
              subtitle={
                n.instanceType && (
                  <Content component="small" className="pf-v6-u-text-color-subtle">
                    {n.instanceType}
                  </Content>
                )
              }
            />
          </Td>
          <Td dataLabel="Model">{gpuModel(n.product)}</Td>
          <Td dataLabel="GPUs">{n.count}</Td>
          <Td dataLabel="Memory">{gpuMemory(n.memoryMib) ?? EMPTY_VALUE}</Td>
          <Td dataLabel="Architecture">{architectureText(n.family, n.computeCapability) ?? EMPTY_VALUE}</Td>
          <Td dataLabel="Driver">{driverText(n.driverVersion, n.cudaRuntimeVersion) ?? EMPTY_VALUE}</Td>
          <Td dataLabel="Sharing">{gpuSharing(n.sharing, n.product) ?? EMPTY_VALUE}</Td>
          <Td dataLabel="Status">
            <StatusLabel isCompact status={n.ready ? 'Ready' : 'Not ready'} />
          </Td>
        </Tr>
      ))}
    </Tbody>
  </Table>
);

const NotReported: React.FC<{ children: string }> = ({ children }) => (
  <Content component="p" className="pf-v6-u-text-color-subtle">
    {children}
  </Content>
);

const Section: React.FC<{ title: string; help?: React.ReactNode; children: React.ReactNode }> = ({
  title,
  help,
  children,
}) => (
  <Card isFullHeight>
    <CardBody>
      <DetailsSection title={title} help={help}>
        {children}
      </DetailsSection>
    </CardBody>
  </Card>
);

/** A cluster at /clusters/:name: its AI grid membership, what the hub knows about it, and its health. */
export const ClusterDetailsPage: React.FC = () => {
  const { name = '' } = useParams();
  const { search, hash, state } = useLocation();
  const routeState: { registrationId?: string } | null = state;
  const markedRegistration = new URLSearchParams(search).get('clusterSource') === 'fulfillment';
  const registrationId = markedRegistration ? name : routeState?.registrationId;
  const { followWrite } = useBackgroundWrites();
  const { data: loadedCluster, loaded, error, refresh } = useCluster({ name, registrationId });
  const writes = useMembershipWrites();
  const { user } = useConsoleSession();
  const { listPath, title } = useClusterPages();
  const canManage = !!user?.isProviderAdmin;
  const [change, setChange] = useState<MembershipChange>();
  // The AI grid cluster whose Edit dialog is open.
  const [editing, setEditing] = useState<ClusterView>();
  // The cluster as Add, Remove or Edit returned it, shown until a load started after that change
  // succeeds: a slow or failed reload can't bring back the membership (or the version) from before
  // it, and neither can a reload started earlier.
  const [confirmed, setConfirmed] = useState<ClusterView>();
  const lastReload = useRef(0);
  const identity = loadedCluster ? clusterId(loadedCluster) : undefined;
  const clusterKey = JSON.stringify([name, loadedCluster?.registration !== undefined, identity]);
  const [previousClusterKey, setPreviousClusterKey] = useState(clusterKey);
  if (previousClusterKey !== clusterKey) {
    setPreviousClusterKey(clusterKey);
    setChange(undefined);
    setEditing(undefined);
    setConfirmed(undefined);
  } else if (confirmed?.registration && loadedCluster && loadedCluster.version >= confirmed.version) {
    setConfirmed(undefined);
  }
  const cluster = loadedCluster && previousClusterKey === clusterKey ? (confirmed ?? loadedCluster) : undefined;

  /** Provider writes use the explicit reload. Fulfillment reads replace the snapshot by version. */
  const reload = () => {
    const id = ++lastReload.current;
    void refresh().then((ok) => {
      if (ok && id === lastReload.current) {
        setConfirmed((current) => (current?.registration ? current : undefined));
      }
    });
  };

  /**
   * Adds the cluster to AI grid or removes it, then reloads it; throws for the modal to show. The
   * notification center says it was done and follows what the hub does next.
   */
  const applyChange = async (change: MembershipChange, membership?: GridMembership) => {
    // A 409 loads the cluster again into the open dialog, as on the Clusters list.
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
    if (updated) setConfirmed(updated);
    setChange(undefined);
    if (updated && !updated.registration) followWrite(membershipTarget(updated, membership));
    reload();
  };

  /**
   * Saves the cluster's edited labels, then reloads it; throws for the modal to show. The
   * notification center says they were saved, and follows the provisioning a role set starts.
   */
  const applyEdit = async (edited: ClusterView, labels: Record<string, string>) => {
    // A 409 loads the cluster again into the open dialog, as on the Clusters list.
    const updated = await editCluster(writes, edited, labels, {
      reload: writes.loadCluster,
      onConflict: (current) => {
        if (current) setEditing((open) => (open && clusterId(open) === clusterId(current) ? current : open));
        reload();
      },
    });
    if (updated) setConfirmed(updated);
    setEditing(undefined);
    if (updated && !updated.registration) followWrite(editTarget(edited, labels));
    reload();
  };

  const actions = cluster && (
    <Flex spaceItems={{ default: 'spaceItemsSm' }}>
      {cluster.consoleUrl && (
        <Button
          variant="secondary"
          component="a"
          href={cluster.consoleUrl}
          target="_blank"
          rel="noopener noreferrer"
          icon={<ExternalLinkAltIcon />}
          iconPosition="end"
        >
          OpenShift console
        </Button>
      )}
      {canManage && (
        <SimpleMenuActions
          toggleLabel="Actions"
          ariaLabel={`Actions for ${cluster.name}`}
          testId="cluster-actions"
          dropdownItems={membershipActions(cluster, setChange, setEditing)}
        />
      )}
    </Flex>
  );

  const body = () => {
    if (!cluster) {
      return null;
    }
    return (
      <Grid hasGutter>
        {cluster.registration && (
          <GridItem>
            <ClusterRegistrationStatus cluster={cluster} />
          </GridItem>
        )}
        <GridItem md={6}>
          <Section title="AI grid" help={cluster.aiGridEnabled ? AI_GRID_SUMMARY : undefined}>
            {cluster.aiGridEnabled ? (
              <DetailsList items={aiGridItems(cluster)} aria-label="AI grid membership" />
            ) : (
              <Stack hasGutter>
                <Content component="p">{AI_GRID_SUMMARY}</Content>
                {canManage && (
                  <div>
                    <AddToGridButton cluster={cluster} onAdd={() => setChange({ cluster, join: true })} />
                  </div>
                )}
              </Stack>
            )}
          </Section>
        </GridItem>
        <GridItem md={6}>
          <Section title="Cluster">
            <DetailsList
              items={[
                ...(cluster.registration?.hubId ? [{ term: 'Hub', value: cluster.registration.hubId }] : []),
                ...clusterItems(cluster),
              ]}
              aria-label="Cluster"
            />
          </Section>
        </GridItem>
        <GridItem md={6}>
          <Section
            title="Capacity"
            help="The resources of the cluster's nodes, as reported by the hub. Schedulable GPUs is the number of GPUs that workloads can request. A time-sliced or MPS-shared GPU counts once for each share."
          >
            {cluster.capacity ? (
              <DetailsList items={capacityItems(cluster)} aria-label="Capacity" />
            ) : (
              <NotReported>Capacity is not reported for this cluster.</NotReported>
            )}
          </Section>
        </GridItem>
        <GridItem md={6}>
          <Section title="GPUs" help="GPU details reported by the cluster's GPU nodes.">
            {cluster.gpus ? (
              <DetailsList items={gpuItems(cluster.gpus)} aria-label="GPUs" />
            ) : gpuCount(cluster) === undefined ? (
              <NotReported>GPUs are not reported for this cluster.</NotReported>
            ) : (
              <Content component="p" className="pf-v6-u-text-color-subtle" data-testid="cluster-gpus-not-reported">
                {gpuCount(cluster)
                  ? `The hub reports ${gpuCountText(gpuCount(cluster) ?? 0)} for this cluster, but no GPU node details are available yet.`
                  : 'The hub reports no GPUs on this cluster.'}
              </Content>
            )}
          </Section>
        </GridItem>
        {cluster.gpus && (
          <GridItem>
            <Section title="GPU nodes">
              <GPUNodesTable nodes={cluster.gpus.nodes} />
            </Section>
          </GridItem>
        )}
      </Grid>
    );
  };

  if (loadedCluster?.registration && (!markedRegistration || identity !== name)) {
    return (
      <Navigate
        replace
        to={{
          pathname: clusterDetailsPath(listPath, loadedCluster.registration.id),
          search: fulfillmentClusterSearch(search),
          hash,
        }}
      />
    );
  }

  return (
    <>
      <PageStateSection
        key={clusterKey}
        title={cluster?.name ?? title}
        headerAction={actions}
        breadcrumb={
          <Breadcrumb>
            <BreadcrumbItem>
              <Link to={listPath}>{title}</Link>
            </BreadcrumbItem>
            <BreadcrumbItem isActive>{cluster?.name ?? name}</BreadcrumbItem>
          </Breadcrumb>
        }
        loaded={loaded}
        error={error}
        onRetry={reload}
        subject="Clusters"
        object="cluster"
        loadingLabel="Loading cluster"
        notFound={{
          what: 'Cluster',
          name: cluster?.name ?? name,
          listPath,
          listLabel: title,
        }}
      >
        {body()}
      </PageStateSection>
      {cluster && change && (
        <MembershipModal
          {...change}
          onConfirm={(membership) => applyChange(change, membership)}
          onClose={() => setChange(undefined)}
        />
      )}
      {cluster && editing && (
        <EditClusterModal
          cluster={editing}
          onConfirm={(labels) => applyEdit(editing, labels)}
          onClose={() => setEditing(undefined)}
        />
      )}
    </>
  );
};
