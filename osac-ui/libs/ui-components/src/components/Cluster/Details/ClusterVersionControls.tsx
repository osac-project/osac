import { useId, useState } from 'react';
import { Button, Content, Flex, FlexItem, Label } from '@patternfly/react-core';

import {
  type Cluster,
  ClusterConditionType,
  ClusterState,
  ClusterUpgradeState,
  ClusterVersions,
  ConditionStatus,
} from '@osac/types';

import {
  type ClusterUpgradeChoiceResult,
  resolveClusterUpgradeChoices,
} from './clusterUpgradeChoices';
import UpgradeClusterDialog from './UpgradeClusterDialog';
import { useGetResource, useListAllResources } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { getActiveClusterUpgrade } from '../ListPage/clusterDisplay';

interface ClusterVersionControlsProps {
  cluster: Cluster;
  readOnly?: boolean;
  upgradeAdmissionStale?: boolean;
}

type UpgradeActionState =
  | { kind: 'hidden' }
  | { kind: 'loading' }
  | { kind: 'available' }
  | { kind: 'blocked'; reason: string };

const countCurrentWorkerNodes = (cluster: Cluster): number => {
  const statusNodeSets = cluster.status?.nodeSets ?? {};
  const specNodeSets = cluster.spec?.nodeSets ?? {};
  const nodeSetIds = new Set([...Object.keys(statusNodeSets), ...Object.keys(specNodeSets)]);
  let count = 0;
  for (const id of nodeSetIds) {
    count += statusNodeSets[id]?.size ?? specNodeSets[id]?.size ?? 0;
  }
  return count;
};

const ClusterVersionControls = ({
  cluster,
  readOnly = false,
  upgradeAdmissionStale,
}: ClusterVersionControlsProps) => {
  const { t } = useTranslation();
  const reasonId = useId();
  const [openClusterId, setOpenClusterId] = useState<string>();
  const dialogOpen = openClusterId === cluster.id;
  const configuredVersionId = cluster.spec?.version?.id;
  const hideUpgradeControls =
    readOnly ||
    cluster.status?.state === ClusterState.FAILED ||
    cluster.status?.state === ClusterState.DELETING ||
    cluster.status?.state === ClusterState.DELETE_FAILED;
  const observedVersion = cluster.status?.observedVersion;
  const activeUpgrade = getActiveClusterUpgrade(cluster);
  const targetVersion = activeUpgrade?.targetVersion;
  const upgradeTimedOut = activeUpgrade?.state === ClusterUpgradeState.TIMED_OUT;
  const admission = cluster.status?.conditions.find(
    (condition) => condition.type === ClusterConditionType.UPGRADE_ADMISSIBLE,
  );
  const canLoadOptions =
    !hideUpgradeControls &&
    !upgradeAdmissionStale &&
    admission?.status === ConditionStatus.TRUE &&
    Boolean(configuredVersionId);
  const configuredVersionQuery = useGetResource(
    ClusterVersions,
    { id: configuredVersionId ?? '' },
    { enabled: canLoadOptions },
  );
  const catalogQuery = useListAllResources(ClusterVersions, undefined, {
    enabled: canLoadOptions,
  });
  const configuredVersion = configuredVersionQuery.data?.object;

  let choices: ClusterUpgradeChoiceResult = { eligibleTargets: [] };
  let action: UpgradeActionState;
  if (hideUpgradeControls) {
    action = { kind: 'hidden' };
  } else if (!upgradeAdmissionStale && admission?.status === ConditionStatus.FALSE) {
    action = {
      kind: 'blocked',
      reason:
        admission.message ||
        admission.reason ||
        t('The cluster cannot accept an upgrade right now.'),
    };
  } else if (!canLoadOptions) {
    action = { kind: 'blocked', reason: t('Upgrade eligibility is unavailable.') };
  } else if (
    configuredVersionQuery.isLoading ||
    catalogQuery.isLoading ||
    catalogQuery.isPlaceholderData
  ) {
    action = { kind: 'loading' };
  } else if (configuredVersionQuery.isError || catalogQuery.isError) {
    action = { kind: 'blocked', reason: t('Could not load upgrade options.') };
  } else {
    choices = resolveClusterUpgradeChoices(configuredVersion, catalogQuery.data?.items ?? [], t);
    action = choices.blockedReason
      ? { kind: 'blocked', reason: choices.blockedReason }
      : { kind: 'available' };
  }

  let upgradeLabel;
  if (activeUpgrade?.state === ClusterUpgradeState.PENDING) {
    upgradeLabel = <Label color="blue">{t('Upgrade pending')}</Label>;
  } else if (upgradeTimedOut) {
    upgradeLabel = (
      <Label status="warning" isCompact>
        {t('Upgrade timed out')}
      </Label>
    );
  } else if (activeUpgrade) {
    upgradeLabel = <Label color="blue">{t('Upgrade in progress')}</Label>;
  } else if (action.kind === 'available') {
    upgradeLabel = <Label color="orange">{t('Upgrade available')}</Label>;
  } else if (action.kind === 'blocked') {
    upgradeLabel = <Label color="grey">{t('No upgrade available')}</Label>;
  }

  const blockedReason = action.kind === 'blocked' ? action.reason : undefined;
  const progressMessage = upgradeTimedOut
    ? t('HyperShift may still complete the upgrade.')
    : activeUpgrade?.message;

  return (
    <>
      <Flex
        alignItems={{ default: 'alignItemsCenter' }}
        spaceItems={{ default: 'spaceItemsSm' }}
        flexWrap={{ default: 'wrap' }}
      >
        <FlexItem>
          {observedVersion || '—'}
          {targetVersion && targetVersion !== observedVersion ? ` → ${targetVersion}` : null}
        </FlexItem>
        {upgradeLabel && <FlexItem>{upgradeLabel}</FlexItem>}
        {(action.kind === 'available' || action.kind === 'blocked') && (
          <FlexItem>
            <Button
              variant="link"
              isInline
              isAriaDisabled={action.kind === 'blocked'}
              onClick={() => setOpenClusterId(cluster.id)}
              aria-describedby={blockedReason ? reasonId : undefined}
            >
              {t('Upgrade cluster')}
            </Button>
          </FlexItem>
        )}
      </Flex>
      {progressMessage && progressMessage !== blockedReason && (
        <Content component="p">{progressMessage}</Content>
      )}
      {action.kind === 'loading' && (
        <Content component="p">{t('Checking upgrade options')}</Content>
      )}
      {blockedReason && (
        <Content component="p" id={reasonId}>
          {blockedReason}
        </Content>
      )}
      {dialogOpen && (
        <UpgradeClusterDialog
          clusterId={cluster.id}
          currentVersion={observedVersion}
          eligibleVersions={choices.eligibleTargets}
          blockedReason={
            blockedReason ??
            (action.kind === 'available' ? undefined : t('Upgrade eligibility is unavailable.'))
          }
          workerNodeCount={countCurrentWorkerNodes(cluster)}
          onClose={() => setOpenClusterId(undefined)}
        />
      )}
    </>
  );
};

export default ClusterVersionControls;
