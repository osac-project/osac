import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Label,
} from '@patternfly/react-core';

import { type Cluster, ClusterUpgradeState, type ClusterVersion } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { GuestOsIcon } from '../../shared/GuestOsIcon';
import ClusterVersionLifecycleLabel from '../ClusterVersionLifecycleLabel';
import { getActiveClusterUpgrade } from './clusterDisplay';

interface ClusterResourcesProps {
  cluster: Cluster;
  clusterVersion?: ClusterVersion;
}

const ClusterResources = ({ cluster, clusterVersion }: ClusterResourcesProps) => {
  const { t } = useTranslation();
  const observedVersion = cluster.status?.observedVersion;
  const versionLabel = observedVersion ? `OpenShift ${observedVersion}` : '—';
  const activeUpgrade = getActiveClusterUpgrade(cluster);
  const targetVersion = activeUpgrade?.targetVersion;
  const upgradeTimedOut = activeUpgrade?.state === ClusterUpgradeState.TIMED_OUT;

  const specNodeSets = cluster.spec?.nodeSets;
  const statusNodeSets = cluster.status?.nodeSets ?? {};

  const keys = specNodeSets ? Object.keys(specNodeSets) : [];

  let desired = 0;
  let ready = 0;
  if (specNodeSets) {
    for (const key of keys) {
      desired += specNodeSets?.[key].size ?? 0;
      ready += statusNodeSets[key]?.size ?? 0;
    }
  }

  const poolsCountText = t('{{count}} pool', { count: keys.length });
  const nodeSetsSummary =
    keys.length > 0 && desired > 0
      ? `${poolsCountText} · ${t('{{ready}} of {{desired}} nodes ready', {
          ready,
          desired,
        })}`
      : '-';

  return (
    <DescriptionList isHorizontal isCompact>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Cluster version')}</DescriptionListTerm>
        <DescriptionListDescription>
          <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
            {observedVersion ? (
              <FlexItem>
                <GuestOsIcon os="rhel" size="sm" />
              </FlexItem>
            ) : null}
            <FlexItem>
              {versionLabel}
              {targetVersion && targetVersion !== observedVersion ? ` → ${targetVersion}` : null}
            </FlexItem>
            {activeUpgrade ? (
              <FlexItem>
                {upgradeTimedOut ? (
                  <Label status="warning" isCompact>
                    {t('Upgrade timed out')}
                  </Label>
                ) : (
                  <Label color="blue">{t('Upgrade in progress')}</Label>
                )}
              </FlexItem>
            ) : clusterVersion ? (
              <FlexItem>
                <ClusterVersionLifecycleLabel clusterVersion={clusterVersion} />
              </FlexItem>
            ) : null}
          </Flex>
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Node sets')}</DescriptionListTerm>
        <DescriptionListDescription>{nodeSetsSummary}</DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

export default ClusterResources;
