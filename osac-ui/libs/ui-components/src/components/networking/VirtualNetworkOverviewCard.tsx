import {
  Card,
  CardBody,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Grid,
  GridItem,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { NATGateway, VirtualNetwork } from '@osac/types';
import { securityGroupsListPath } from '@osac/ui-components/components/networking/security-group-list-utils';
import { subnetsListPath } from '@osac/ui-components/components/networking/subnet-list-utils';
import VirtualNetworkCountLink from '@osac/ui-components/components/networking/VirtualNetworkCountLink';
import VirtualNetworkLoadedField from '@osac/ui-components/components/networking/VirtualNetworkLoadedField';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';

import { CidrDisplay } from './CidrDisplay';
import NatGatewayField from './NatGatewayField';
import { VirtualNetworkStatusLabel } from './VirtualNetworkStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';

interface VirtualNetworkOverviewCardProps {
  virtualNetwork: VirtualNetwork;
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
}

const VirtualNetworkOverviewCard = ({
  virtualNetwork,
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
}: VirtualNetworkOverviewCardProps) => {
  const { t } = useTranslation();
  const name = virtualNetwork.metadata?.name ?? virtualNetwork.id;
  const project = virtualNetwork.metadata?.project;

  return (
    <Card>
      <CardBody>
        <Grid hasGutter>
          <GridItem md={4}>
            <Stack hasGutter>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Overview')}
                </Title>
              </StackItem>
              <StackItem>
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
                      {project === '' ? t('Root') : (project ?? '—')}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      <Timestamp value={virtualNetwork.metadata?.creationTimestamp} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </StackItem>
            </Stack>
          </GridItem>

          <GridItem md={4}>
            <Stack hasGutter>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Configuration')}
                </Title>
              </StackItem>
              <StackItem>
                <DescriptionList isCompact>
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('IPv4 CIDR')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      <CidrDisplay ipv4Cidr={virtualNetwork.spec?.ipv4Cidr} />
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </StackItem>
            </Stack>
          </GridItem>

          <GridItem md={4}>
            <Stack hasGutter>
              <StackItem>
                <Title headingLevel="h2" size="lg">
                  {t('Inventory')}
                </Title>
              </StackItem>
              <StackItem>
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
                      <VirtualNetworkLoadedField
                        unavailableAriaLabel={t('Failed to load NAT gateway')}
                        isLoading={natGatewayLoading}
                        error={natGatewayError}
                      >
                        <NatGatewayField
                          natGatewayWithAddress={
                            natGateway ? { natGateway, address: natAddress } : undefined
                          }
                          showAddress
                          showCreateLink
                        />
                      </VirtualNetworkLoadedField>
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                </DescriptionList>
              </StackItem>
            </Stack>
          </GridItem>
        </Grid>
      </CardBody>
    </Card>
  );
};

export default VirtualNetworkOverviewCard;
