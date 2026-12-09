import {
  CardBody,
  CardFooter,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  Flex,
  FlexItem,
} from '@patternfly/react-core';
import RhUiZoneIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-zone-icon';

import type { Project, VirtualNetwork } from '@osac/types';
import {
  type NatGatewayWithAddress,
  isDefaultNetworkingResource,
} from '@osac/ui-components/api/v1/networking';
import { securityGroupsListPath } from '@osac/ui-components/components/networking/security-group-list-utils';
import { subnetsListPath } from '@osac/ui-components/components/networking/subnet-list-utils';
import SystemManagedBadge from '@osac/ui-components/components/networking/SystemManagedBadge';
import { virtualNetworkDeleteGuard } from '@osac/ui-components/components/networking/virtual-network-delete-reason';
import VirtualNetworkActionsMenu from '@osac/ui-components/components/networking/VirtualNetworkActionsMenu';
import VirtualNetworkCountLink from '@osac/ui-components/components/networking/VirtualNetworkCountLink';
import VirtualNetworkLoadedField from '@osac/ui-components/components/networking/VirtualNetworkLoadedField';
import ListPageCard from '@osac/ui-components/components/Page/ListPageCard';
import OsacCardFooterRow from '@osac/ui-components/components/Primitives/OsacCardFooterRow';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';

import { CidrDisplay } from './CidrDisplay';
import NatGatewayField from './NatGatewayField';
import ProjectPathLink from './ProjectPathLink';
import { getVirtualNetworkName } from './virtual-network-list-utils';
import { VirtualNetworkStatusLabel } from './VirtualNetworkStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';
import ResourceNameField from '../Resource/ResourceNameField';

interface VirtualNetworkCardProps {
  virtualNetwork: VirtualNetwork;
  projectsByPath: Map<string, Project>;
  subnetCount: number;
  subnetsLoading?: boolean;
  subnetsError?: unknown;
  securityGroupCount: number;
  securityGroupsLoading?: boolean;
  securityGroupsError?: unknown;
  natGatewayWithAddress?: NatGatewayWithAddress;
  natGatewaysLoading?: boolean;
  natGatewaysError?: unknown;
}

const VirtualNetworkCard = ({
  virtualNetwork,
  projectsByPath,
  subnetCount,
  subnetsLoading,
  subnetsError,
  securityGroupCount,
  securityGroupsLoading,
  securityGroupsError,
  natGatewayWithAddress,
  natGatewaysLoading,
  natGatewaysError,
}: VirtualNetworkCardProps) => {
  const { t } = useTranslation();
  const name = getVirtualNetworkName(virtualNetwork);
  const deleteGuard = virtualNetworkDeleteGuard(t, virtualNetwork, {
    subnetCount,
    securityGroupCount,
    hasNatGateway: Boolean(natGatewayWithAddress),
  });

  return (
    <ListPageCard
      title={
        <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
          <FlexItem>
            <ResourceNameField
              resource={virtualNetwork}
              title={name}
              detailsUrl={`/networking/virtual-networks/${virtualNetwork.id}`}
            />
          </FlexItem>
          {isDefaultNetworkingResource(virtualNetwork) ? (
            <FlexItem>
              <SystemManagedBadge />
            </FlexItem>
          ) : null}
        </Flex>
      }
      icon={<RhUiZoneIcon />}
      statusLabel={<VirtualNetworkStatusLabel state={virtualNetwork.status?.state} />}
      actionMenu={
        <VirtualNetworkActionsMenu virtualNetwork={virtualNetwork} deleteGuard={deleteGuard} />
      }
    >
      <CardBody>
        <DescriptionList isCompact isHorizontal>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('IPv4 CIDR')}</DescriptionListTerm>
            <DescriptionListDescription>
              <CidrDisplay ipv4Cidr={virtualNetwork.spec?.ipv4Cidr} />
            </DescriptionListDescription>
          </DescriptionListGroup>
          <Divider />
          <DescriptionListGroup>
            <DescriptionListTerm>{t('NAT gateway')}</DescriptionListTerm>
            <DescriptionListDescription>
              <VirtualNetworkLoadedField
                unavailableAriaLabel={t('Failed to load NAT gateways')}
                isLoading={natGatewaysLoading}
                error={natGatewaysError}
              >
                <NatGatewayField natGatewayWithAddress={natGatewayWithAddress} />
              </VirtualNetworkLoadedField>
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Subnets')}</DescriptionListTerm>
            <DescriptionListDescription>
              <VirtualNetworkCountLink
                to={subnetsListPath(virtualNetwork.id)}
                count={subnetCount}
                ariaLabel={t('View subnets for {{name}}', { name })}
                unavailableAriaLabel={t('Failed to load subnets')}
                isLoading={subnetsLoading}
                error={subnetsError}
              />
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Security groups')}</DescriptionListTerm>
            <DescriptionListDescription>
              <VirtualNetworkCountLink
                to={securityGroupsListPath(virtualNetwork.id)}
                count={securityGroupCount}
                ariaLabel={t('View security groups for {{name}}', { name })}
                unavailableAriaLabel={t('Failed to load security groups')}
                isLoading={securityGroupsLoading}
                error={securityGroupsError}
              />
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      </CardBody>
      <Divider />
      <CardFooter>
        <OsacCardFooterRow
          term={t('Project')}
          description={
            <ProjectPathLink
              projectPath={virtualNetwork.metadata?.project}
              tenant={virtualNetwork.metadata?.tenant}
              projectsByPath={projectsByPath}
            />
          }
        />
        <OsacCardFooterRow
          term={t('Created')}
          description={<Timestamp value={virtualNetwork.metadata?.creationTimestamp} />}
        />
      </CardFooter>
    </ListPageCard>
  );
};

export default VirtualNetworkCard;
