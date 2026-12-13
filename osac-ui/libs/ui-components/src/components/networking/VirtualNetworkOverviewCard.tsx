import {
  Card,
  CardBody,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Grid,
  GridItem,
  Title,
} from '@patternfly/react-core';

import type { NATGateway, Project, VirtualNetwork } from '@osac/types';
import { securityGroupsListPath } from '@osac/ui-components/components/networking/security-group-list-utils';
import { subnetsListPath } from '@osac/ui-components/components/networking/subnet-list-utils';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';

import { CidrDisplay } from './CidrDisplay';
import ProjectPathLink from './ProjectPathLink';
import VirtualNetworkCountLink from './VirtualNetworkCountLink';
import VirtualNetworkNatGatewayRow from './VirtualNetworkNatGatewayRow';
import { VirtualNetworkStatusLabel } from './VirtualNetworkStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';

interface VirtualNetworkOverviewCardProps {
  virtualNetwork: VirtualNetwork;
  projectsByPath: Map<string, Project>;
  subnetCount: number;
  subnetsLoading?: boolean;
  subnetsError?: unknown;
  securityGroupCount: number;
  securityGroupsLoading?: boolean;
  securityGroupsError?: unknown;
  natGateway?: NATGateway;
  natAddress?: string;
  natGatewayLoading?: boolean;
  natGatewayError?: unknown;
  onAttachNatGateway: () => void;
  onDetachNatGateway: (natGateway: NATGateway) => void;
}

const VirtualNetworkOverviewCard = ({
  virtualNetwork,
  projectsByPath,
  subnetCount,
  subnetsLoading,
  subnetsError,
  securityGroupCount,
  securityGroupsLoading,
  securityGroupsError,
  natGateway,
  natAddress,
  natGatewayLoading,
  natGatewayError,
  onAttachNatGateway,
  onDetachNatGateway,
}: VirtualNetworkOverviewCardProps) => {
  const { t } = useTranslation();
  const name = virtualNetwork.metadata?.name ?? virtualNetwork.id;

  return (
    <Card>
      <CardBody>
        <Grid hasGutter>
          <GridItem md={4}>
            <Title headingLevel="h3" size="md">
              {t('Overview')}
            </Title>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <VirtualNetworkStatusLabel state={virtualNetwork.status?.state} />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <ProjectPathLink
                    projectPath={virtualNetwork.metadata?.project}
                    tenant={virtualNetwork.metadata?.tenant}
                    projectsByPath={projectsByPath}
                  />
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <Timestamp value={virtualNetwork.metadata?.creationTimestamp} />
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </GridItem>

          <GridItem md={4}>
            <Title headingLevel="h3" size="md">
              {t('Configuration')}
            </Title>
            <DescriptionList isCompact>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('IPv4 CIDR')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <CidrDisplay ipv4Cidr={virtualNetwork.spec?.ipv4Cidr} />
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </GridItem>

          <GridItem md={4}>
            <Title headingLevel="h3" size="md">
              {t('Inventory')}
            </Title>
            <DescriptionList isCompact>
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
              <DescriptionListGroup>
                <DescriptionListTerm>{t('NAT gateway')}</DescriptionListTerm>
                <DescriptionListDescription>
                  <VirtualNetworkNatGatewayRow
                    natGateway={natGateway}
                    natAddress={natAddress}
                    isLoading={natGatewayLoading}
                    error={natGatewayError}
                    onAttach={onAttachNatGateway}
                    onDetach={onDetachNatGateway}
                  />
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </GridItem>
        </Grid>
      </CardBody>
    </Card>
  );
};

export default VirtualNetworkOverviewCard;
