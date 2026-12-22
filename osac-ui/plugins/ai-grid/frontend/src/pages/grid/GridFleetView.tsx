import { clusterDisplayName, clusterId } from '../clusters/clusterView';
// Layout adapted from the reference VisionModelFleetPage.
// Ported from krisv/ai-grid-cloud-provider-poc src/app/pages/grid/GridFleetView.tsx at 62319b8.
// The console makes each card one control (no links nested in it), drops the map's status chips
// (the legend and the cards already show status), moves the summary above the map, and lays the
// drawer details out as the other pages do.
import { useState } from 'react';
import {
  Alert,
  Button,
  Card,
  CardBody,
  CardHeader,
  CardTitle,
  Flex,
  FlexItem,
  Grid,
  GridItem,
  Icon,
  Label,
  List,
  ListItem,
  Popover,
  SearchInput,
  Stack,
  Title,
  ToggleGroup,
  ToggleGroupItem,
} from '@patternfly/react-core';
import { AngleLeftIcon, InfoCircleIcon } from '@patternfly/react-icons';
import { Link, useSearchParams } from 'react-router-dom';
import { titleOf, type ModelView } from '../models/modelView';
import { ModelStatusLabel } from '../models/ModelStatus';
import { clusterDetailsLink, useClusterPages } from '../clusters/clusterPages';
import type { ClusterView } from '../clusters/clusterView';
import { DetailsList } from '../../components/DetailsList';
import { DetailsSection } from '../../components/DetailsSection';
import { HelpPopover } from '../../components/HelpPopover';
import { StatCard } from '../../components/StatCard';
import { StatusLabel } from '../../components/StatusLabel';
import { SubtleText } from '../../components/SubtleText';
import { NoResultsState } from '../../components/states/NoResultsState';
import { SectionEmptyState } from '../../components/states/SectionEmptyState';
import { useCatalogPages } from '../catalogPages';
import { GridFleetMap } from './GridFleetMap';
import type { TileLayerConfig } from './tiles';
import { GridFleetLayout } from './GridFleetLayout';
import { runtimeImageText } from '../models/modelHardware';
import { MapPositionAbout } from '../clusters/PositionHelp';

/** What the map and its drawer show of a cluster (clusterView.ts). */
export type FleetCluster = Pick<
  ClusterView,
  'name' | 'status' | 'location' | 'site' | 'siteName' | 'region' | 'latitude' | 'longitude' | 'provisioningStatus'
> &
  Partial<Pick<ClusterView, 'locationSource' | 'locationProblem' | 'registration'>>;

/** A cluster by its name, or a model by its id. */
type Selection = { kind: 'cluster' | 'model'; name: string };

type Props = {
  clusters: FleetCluster[];
  clustersByName: ReadonlyMap<string, FleetCluster | undefined>;
  models?: ModelView[];
  modelsError?: string;
  tiles: TileLayerConfig | null | undefined;
};

/** Where a cluster is, for its card and drawer: "site · region", either alone, or nothing. */
const whereOf = (cluster: FleetCluster) => [cluster.siteName, cluster.region].filter(Boolean).join(' · ');

const hasCoordinates = (c: FleetCluster) => c.latitude !== undefined && c.longitude !== undefined;

/** The availability filter: All, then each cluster status by the word the labels use. */
const availabilityFilters: FleetCluster['status'][] = ['Ready', 'Unavailable', 'Unknown'];

/** A link can open the drawer on a cluster (?cluster=<name>) or a model (?model=<id>, the model's id). */
const selectionFrom = (params: URLSearchParams): Selection | null => {
  const cluster = params.get('cluster');
  const model = params.get('model');
  return cluster ? { kind: 'cluster', name: cluster } : model ? { kind: 'model', name: model } : null;
};

/**
 * A card in the drawer's list: one control that opens the item, with its status beside the name.
 * The label has no tooltip, which would put a second control in the card; a model's card shows
 * its Status word (status.state), as the Models list does, and its panel explains it.
 */
const FleetCard: React.FC<{
  id: string;
  title: string;
  status: string;
  actionLabel: string;
  onOpen: () => void;
  children: React.ReactNode;
}> = ({ id, title, status, actionLabel, onOpen, children }) => (
  <Card isClickable isCompact id={`fleet-card-${id}`}>
    <CardHeader
      selectableActions={{
        onClickAction: onOpen,
        selectableActionId: `fleet-card-action-${id}`,
        selectableActionAriaLabel: actionLabel,
      }}
    >
      {/* In the title, not in actions: PatternFly's clickable-only cards may not carry actions. */}
      <CardTitle>
        <Flex
          justifyContent={{ default: 'justifyContentSpaceBetween' }}
          alignItems={{ default: 'alignItemsFlexStart' }}
          flexWrap={{ default: 'nowrap' }}
          spaceItems={{ default: 'spaceItemsSm' }}
        >
          <span className="pf-v6-u-text-break-word">{title}</span>
          <StatusLabel isCompact status={status} />
        </Flex>
      </CardTitle>
    </CardHeader>
    <CardBody>
      <Stack>{children}</Stack>
    </CardBody>
  </Card>
);

const NOT_SHOWN_REASON = 'Clusters are not shown on the map when their positions are missing or invalid.';

const notShownTitle = (n: number) => `${n} ${n === 1 ? 'cluster' : 'clusters'} not shown`;

/** One count in the Cluster details card: the number, its name under it, and an optional control. */
const Count: React.FC<{ value: number; label: string; extra?: React.ReactNode }> = ({ value, label, extra }) => (
  <Stack>
    <span className="pf-v6-u-font-size-2xl pf-v6-u-font-weight-bold">{value}</span>
    <span>
      {label} {extra}
    </span>
  </Stack>
);

/**
 * The clusters in the AI grid: how many, how many are Ready, and, when some have no usable map
 * position, how many the map leaves out, with an info popover naming them and saying how a
 * position is set (UXD's design for RHAI-20006).
 */
const ClusterCountsCard: React.FC<{ clusters: FleetCluster[]; notShown: FleetCluster[] }> = ({
  clusters,
  notShown,
}) => (
  <Card isCompact isFullHeight>
    <CardTitle>
      Cluster details{' '}
      <HelpPopover topic="the cluster details count">
        The total number of OpenShift clusters in the AI grid.
      </HelpPopover>
    </CardTitle>
    <CardBody>
      <Grid hasGutter span={4}>
        <Count value={clusters.length} label="Total" />
        <Count value={clusters.filter((c) => c.status === 'Ready').length} label="Ready" />
        {notShown.length > 0 && (
          <Count
            value={notShown.length}
            label="Not shown"
            extra={
              <Popover
                alertSeverityVariant="info"
                headerIcon={<InfoCircleIcon />}
                headerContent={notShownTitle(notShown.length)}
                bodyContent={
                  <Stack hasGutter>
                    <p>{NOT_SHOWN_REASON} The following clusters do not have a valid map position:</p>
                    <List>
                      {notShown.map((c) => (
                        <ListItem key={clusterId(c)}>{clusterDisplayName(c)}</ListItem>
                      ))}
                    </List>
                    <Title headingLevel="h3" size="md">
                      How to set map position
                    </Title>
                    <MapPositionAbout />
                  </Stack>
                }
              >
                <Button variant="plain" hasNoPadding aria-label="More about the clusters not shown">
                  <Icon status="info">
                    <InfoCircleIcon />
                  </Icon>
                </Button>
              </Popover>
            }
          />
        )}
      </Grid>
    </CardBody>
  </Card>
);

export const GridFleetView: React.FC<Props> = ({ clusters, clustersByName, models, modelsError, tiles }) => {
  const { listPath } = useClusterPages();
  const { modelViewPath } = useCatalogPages();
  const hasModelInventory = models !== undefined;
  const modelData = models ?? [];
  const [params, setParams] = useSearchParams();
  // The URL is the drawer's state: a link or a reload opens the same thing, closing it clears the
  // URL, and navigating to plain /ai-grid (the nav link) closes it.
  const requestedSelection = selectionFrom(params);
  const requestedModel = requestedSelection?.kind === 'model' ? requestedSelection.name : undefined;
  const selectedModel = requestedModel ? modelData.find((model) => model.id === requestedModel) : undefined;
  const missingModel = !!requestedModel && !selectedModel;
  const selection = missingModel ? null : requestedSelection;
  const setSelection = (next: Selection | null) => {
    setParams(
      (previous) => {
        const updated = new URLSearchParams(previous);
        updated.delete('cluster');
        updated.delete('model');
        if (next) updated.set(next.kind, next.name);
        return updated;
      },
      { replace: true },
    );
  };
  // The Back trail belongs to the selection it was built for. When the URL moves the drawer some
  // other way (browser back, a link, the nav), the trail no longer applies and reads as empty.
  const [trail, setTrail] = useState<{ at: string | null; items: Selection[] }>({ at: null, items: [] });
  const keyOf = (s: Selection | null) => (s ? `${s.kind}:${s.name}` : null);
  const history = trail.at === keyOf(selection) ? trail.items : [];
  const [listMode, setMode] = useState<'cluster' | 'model'>(() => requestedSelection?.kind ?? 'cluster');
  const mode = hasModelInventory && !missingModel ? listMode : 'cluster';
  const [search, setSearch] = useState('');
  const [availability, setAvailability] = useState('all');

  const requestedCluster = selection?.kind === 'cluster' ? selection.name : undefined;
  const legacyCluster = requestedCluster ? clustersByName.get(requestedCluster) : undefined;
  const selectedCluster = requestedCluster
    ? (clusters.find((cluster) => clusterId(cluster) === requestedCluster) ??
      (legacyCluster && clusters.find((cluster) => clusterId(cluster) === clusterId(legacyCluster))))
    : undefined;
  const gridNames = new Set(clusters.map((c) => c.name));
  const gridIds = new Set(clusters.map(clusterId));
  const relevantModels = modelData.filter(
    (m) => m.selectedClusters.length === 0 || m.selectedClusters.some((name) => gridNames.has(name)),
  );
  const matches = (model: ModelView, cluster: FleetCluster) => {
    const match = clustersByName.get(cluster.name);
    return match && clusterId(match) === clusterId(cluster) && model.selectedClusters.includes(cluster.name);
  };
  const modelsAt = (cluster: FleetCluster) => modelData.filter((m) => matches(m, cluster));
  const clustersOf = (model: ModelView) => clusters.filter((c) => matches(model, c));
  const query = search.toLowerCase();
  const visibleClusters = clusters.filter(
    (c) =>
      (availability === 'all' || c.status === availability) &&
      `${clusterDisplayName(c)} ${c.site ?? ''} ${whereOf(c)} ${modelsAt(c).map(titleOf).join(' ')}`
        .toLowerCase()
        .includes(query),
  );
  const visibleModels = relevantModels.filter((m) =>
    `${m.id} ${titleOf(m)} ${m.modelName ?? ''} ${m.selectedClusters.join(' ')} ${clustersOf(m).map(clusterDisplayName).join(' ')}`
      .toLowerCase()
      .includes(query),
  );
  const isFiltered = search !== '' || (mode === 'cluster' && availability !== 'all');
  const clearFilters = () => {
    setSearch('');
    setAvailability('all');
  };

  const open = (next: Selection) => {
    setTrail({ at: keyOf(next), items: selection ? [...history, selection] : [] });
    setSelection(next);
  };
  const reset = () => {
    setSelection(null);
    setTrail({ at: null, items: [] });
  };
  const back = () => {
    const previous = history.at(-1) ?? null;
    setTrail({ at: keyOf(previous), items: history.slice(0, -1) });
    setSelection(previous);
  };

  const mapClusters = selectedModel
    ? clustersOf(selectedModel)
    : mode === 'cluster'
      ? visibleClusters
      : clusters.filter((c) => visibleModels.some((m) => matches(m, c)));

  const clusterLinks = (model: ModelView) => {
    return model.selectedClusters.length ? (
      <Flex
        direction={{ default: 'column' }}
        flexWrap={{ default: 'nowrap' }}
        alignItems={{ default: 'alignItemsFlexStart' }}
        spaceItems={{ default: 'spaceItemsSm' }}
      >
        {model.selectedClusters.map((name) => {
          const cluster = clustersByName.get(name);
          return cluster && gridIds.has(clusterId(cluster)) ? (
            <Button
              key={name}
              variant="link"
              isInline
              onClick={() => open({ kind: 'cluster', name: clusterId(cluster) })}
            >
              {clusterDisplayName(cluster)}
            </Button>
          ) : (
            <SubtleText key={name}>{name}</SubtleText>
          );
        })}
      </Flex>
    ) : (
      <SubtleText>No clusters selected.</SubtleText>
    );
  };

  const modelLinks = (cluster: FleetCluster) => {
    const assigned = modelsAt(cluster);
    return assigned.length ? (
      <Flex
        direction={{ default: 'column' }}
        flexWrap={{ default: 'nowrap' }}
        alignItems={{ default: 'alignItemsFlexStart' }}
        spaceItems={{ default: 'spaceItemsSm' }}
      >
        {assigned.map((m) => (
          <Button key={m.id} variant="link" isInline onClick={() => open({ kind: 'model', name: m.id })}>
            {titleOf(m)}
          </Button>
        ))}
      </Flex>
    ) : (
      <SubtleText>{modelsError ? 'Unable to load models.' : 'No models on this cluster.'}</SubtleText>
    );
  };

  const objects = mode === 'cluster' ? 'clusters' : 'models';

  // The same header for a cluster and a model: back, the name with its status, and what it is.
  const head =
    selection && (selectedCluster || selectedModel) ? (
      <Stack hasGutter>
        <div>
          <Button variant="link" isInline icon={<AngleLeftIcon />} onClick={back}>
            {history.length ? 'Back' : mode === 'cluster' ? 'Clusters' : 'Models'}
          </Button>
        </div>
        <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
          <Title headingLevel="h2" size="lg" className="pf-v6-u-text-break-word">
            {selectedCluster ? clusterDisplayName(selectedCluster) : selectedModel && titleOf(selectedModel)}
          </Title>
          {selectedModel ? (
            <ModelStatusLabel model={selectedModel} />
          ) : (
            <StatusLabel isCompact status={selectedCluster?.status ?? 'Unknown'} />
          )}
        </Flex>
        {(selectedModel || (selectedCluster && whereOf(selectedCluster))) && (
          <SubtleText>
            {selectedCluster ? whereOf(selectedCluster) : (selectedModel?.modelName ?? selectedModel?.id)}
          </SubtleText>
        )}
      </Stack>
    ) : (
      <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
        <FlexItem grow={{ default: 'grow' }}>
          <SearchInput
            aria-label={`Filter ${objects}`}
            placeholder="Filter by name"
            value={search}
            onChange={(_, value) => setSearch(value)}
            onClear={() => setSearch('')}
          />
        </FlexItem>
        {hasModelInventory && (
          <ToggleGroup aria-label="Show" isCompact>
            {(['cluster', 'model'] as const).map((value) => (
              <ToggleGroupItem
                key={value}
                text={value === 'cluster' ? 'Clusters' : 'Models'}
                buttonId={`grid-type-${value}`}
                isSelected={mode === value}
                onChange={() => {
                  setMode(value);
                  setSearch('');
                  reset();
                }}
              />
            ))}
          </ToggleGroup>
        )}
      </Flex>
    );

  const clusterDetails = (cluster: FleetCluster) => (
    <Stack hasGutter>
      <DetailsSection title="Cluster" headingLevel="h3">
        <DetailsList
          aria-label="Cluster"
          items={[
            { term: 'Site', value: cluster.siteName },
            { term: 'Site ID', value: cluster.site },
            { term: 'Region', value: cluster.region },
            { term: 'Location label', value: cluster.location },
            {
              term: 'Coordinates',
              value: hasCoordinates(cluster) ? (
                <>
                  {cluster.latitude}, {cluster.longitude}
                  {cluster.locationSource === 'cloud region' && (
                    <>
                      {' '}
                      <SubtleText>from the cloud region</SubtleText>
                    </>
                  )}
                </>
              ) : undefined,
            },
            { term: 'Position error', value: cluster.locationProblem },
            { term: 'Provisioning', value: <StatusLabel isCompact status={cluster.provisioningStatus} /> },
          ]}
        />
      </DetailsSection>
      {hasModelInventory && (
        <DetailsSection
          title="Models on this cluster"
          headingLevel="h3"
          count={modelsAt(cluster).length}
          help="Models deployed to this cluster. A model listed here might still be starting."
        >
          {modelLinks(cluster)}
        </DetailsSection>
      )}
      <Link {...clusterDetailsLink(listPath, cluster)}>View cluster details</Link>
    </Stack>
  );

  const modelDetails = (model: ModelView) => (
    <Stack hasGutter>
      <DetailsSection title="Model configuration" headingLevel="h3">
        <DetailsList
          aria-label="Model configuration"
          items={[
            { term: 'Resource name', value: model.id },
            { term: 'Model', value: model.modelName },
            { term: 'Replicas', value: model.replicas },
            { term: 'Model URI', value: model.modelUri },
            { term: 'Runtime image', value: runtimeImageText(model) },
          ]}
        />
      </DetailsSection>
      <DetailsSection
        title="Clusters"
        headingLevel="h3"
        count={model.selectedClusters.length}
        help="The AI grid clusters selected for this model. Being listed here does not confirm that the model is serving on the cluster."
      >
        {clusterLinks(model)}
      </DetailsSection>
      <Link to={modelViewPath(model.id)}>View model details</Link>
    </Stack>
  );

  const noResults =
    mode === 'model' && !isFiltered ? (
      <SectionEmptyState title="No models" />
    ) : (
      <NoResultsState body="Adjust your filters and try again." onClear={clearFilters} />
    );

  // Not on the map: no position (no annotations, no known cloud region), or annotations to fix. The
  // cards say "No map position" and the drawer names each cluster's problem; the note counts them.
  const notOnMap = clusters.filter((c) => !hasCoordinates(c));

  const list = (
    <Stack hasGutter>
      <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
        <Title headingLevel="h2" size="md">
          {mode === 'cluster' ? 'Clusters' : 'Models'}
        </Title>
        <Label isCompact>{mode === 'cluster' ? visibleClusters.length : visibleModels.length}</Label>
      </Flex>
      {mode === 'cluster' && (
        <ToggleGroup aria-label="Filter cluster availability" isCompact>
          {['all', ...availabilityFilters].map((value) => (
            <ToggleGroupItem
              key={value}
              text={value === 'all' ? 'All' : value}
              buttonId={`availability-${value}`}
              isSelected={availability === value}
              onChange={() => setAvailability(value)}
            />
          ))}
        </ToggleGroup>
      )}
      {(mode === 'cluster' ? visibleClusters.length : visibleModels.length) === 0 && noResults}
      <Stack hasGutter>
        {mode === 'cluster'
          ? visibleClusters.map((c) => {
              const at = modelsAt(c);
              return (
                <FleetCard
                  key={clusterId(c)}
                  id={clusterId(c)}
                  title={clusterDisplayName(c)}
                  status={c.status}
                  actionLabel={`View ${clusterDisplayName(c)} details`}
                  onOpen={() => open({ kind: 'cluster', name: clusterId(c) })}
                >
                  {(whereOf(c) || c.location) && <span>{[whereOf(c), c.location].filter(Boolean).join(' · ')}</span>}
                  {!hasCoordinates(c) && <span>No map position</span>}
                  {hasModelInventory && (
                    <SubtleText>{at.length ? `Models: ${at.map(titleOf).join(', ')}` : 'No models'}</SubtleText>
                  )}
                </FleetCard>
              );
            })
          : visibleModels.map((m) => {
              const names = m.selectedClusters;
              return (
                <FleetCard
                  key={m.id}
                  id={m.id.replace(/\W/g, '-')}
                  title={titleOf(m)}
                  status={m.state}
                  actionLabel={`View ${titleOf(m)} details`}
                  onOpen={() => open({ kind: 'model', name: m.id })}
                >
                  <span>{m.modelName ?? m.id}</span>
                  <SubtleText>{names.length ? `Clusters: ${names.join(', ')}` : 'No clusters'}</SubtleText>
                </FleetCard>
              );
            })}
      </Stack>
      {mode === 'cluster' && notOnMap.length > 0 && (
        <Alert isInline isPlain variant="info" title={notShownTitle(notOnMap.length)} data-testid="clusters-not-on-map">
          <Stack hasGutter>
            <span>{NOT_SHOWN_REASON}</span>
            <Popover bodyContent={<MapPositionAbout />}>
              <Button variant="link" isInline>
                How to set a cluster&apos;s position
              </Button>
            </Popover>
          </Stack>
        </Alert>
      )}
    </Stack>
  );

  const panel = (
    <Stack hasGutter>
      {modelsError && (
        <Alert isInline variant="warning" title="Unable to load models">
          {modelsError}
        </Alert>
      )}
      {missingModel && hasModelInventory && !modelsError && (
        <Alert isInline variant="info" title="Model not found">
          The selected model is not in the catalog.
        </Alert>
      )}
      {selectedCluster ? clusterDetails(selectedCluster) : selectedModel ? modelDetails(selectedModel) : list}
    </Stack>
  );

  const summary: [label: string, value: string, detail: string | undefined, help: string][] = [
    // A site is a site name, else the cloud region, else the ai-grid/site label: what the map names.
    [
      'Sites',
      String(
        new Set(
          clusters.flatMap((c) => {
            const site = c.siteName || c.region || c.site;
            return site ? [site] : [];
          }),
        ).size,
      ),
      undefined,
      'The number of different sites or cloud regions where clusters in the AI grid are located.',
    ],
    // Every model, placed or not (relevantModels keeps those placed on no cluster).
  ];
  if (hasModelInventory) {
    summary.push(['Models', String(relevantModels.length), undefined, 'The total number of models in the AI grid.']);
  }

  return (
    <GridFleetLayout
      summaryColumns={hasModelInventory ? 3 : 6}
      summary={
        <>
          <GridItem md={6}>
            <ClusterCountsCard clusters={clusters} notShown={notOnMap} />
          </GridItem>
          {summary.map(([label, value, detail, help]) => (
            <GridItem md={hasModelInventory ? 3 : 6} key={label}>
              <StatCard label={label} value={value} detail={detail} help={help} />
            </GridItem>
          ))}
        </>
      }
      drawerHead={head}
      drawerBody={panel}
    >
      <GridFleetMap
        clusters={mapClusters}
        selected={selectedCluster ? clusterId(selectedCluster) : null}
        onSelect={(name) => open({ kind: 'cluster', name })}
        tiles={tiles}
        isFiltered={isFiltered && !selectedModel}
      />
    </GridFleetLayout>
  );
};
