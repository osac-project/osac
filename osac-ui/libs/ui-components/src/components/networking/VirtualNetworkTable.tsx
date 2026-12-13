import { useMemo } from 'react';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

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
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';

import { CidrDisplay } from './CidrDisplay';
import NatGatewayField from './NatGatewayField';
import ProjectPathLink from './ProjectPathLink';
import { getVirtualNetworkName } from './virtual-network-list-utils';
import { VirtualNetworkStatusLabel } from './VirtualNetworkStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';
import ResourceNameField from '../Resource/ResourceNameField';

interface VirtualNetworkTableProps {
  virtualNetworks: VirtualNetwork[];
  projectsByPath: Map<string, Project>;
  subnetCountByVirtualNetworkId: Record<string, number>;
  subnetsLoading?: boolean;
  subnetsError?: unknown;
  securityGroupCountByVirtualNetworkId: Record<string, number>;
  securityGroupsLoading?: boolean;
  securityGroupsError?: unknown;
  natGatewaysByVirtualNetworkId: Record<string, NatGatewayWithAddress>;
  natGatewaysLoading?: boolean;
  natGatewaysError?: unknown;
}

const VirtualNetworkTable = ({
  virtualNetworks,
  projectsByPath,
  subnetCountByVirtualNetworkId,
  subnetsLoading,
  subnetsError,
  securityGroupCountByVirtualNetworkId,
  securityGroupsLoading,
  securityGroupsError,
  natGatewaysByVirtualNetworkId,
  natGatewaysLoading,
  natGatewaysError,
}: VirtualNetworkTableProps) => {
  const { t } = useTranslation();

  const columnLabels = useMemo(
    () => ({
      name: t('Name'),
      status: t('Status'),
      ipV4cidr: t('IPv4 CIDR'),
      natGateway: t('NAT gateway'),
      subnets: t('Subnets'),
      securityGroups: t('Security groups'),
      project: t('Project'),
      created: t('Created'),
      actions: t('Actions'),
    }),
    [t],
  );

  return (
    <Table aria-label={t('Virtual networks')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columnLabels.name}</Th>
          <Th>{columnLabels.status}</Th>
          <Th>{columnLabels.ipV4cidr}</Th>
          <Th>{columnLabels.natGateway}</Th>
          <Th>{columnLabels.subnets}</Th>
          <Th>{columnLabels.securityGroups}</Th>
          <Th>{columnLabels.project}</Th>
          <Th>{columnLabels.created}</Th>
          <Th aria-label={columnLabels.actions} />
        </Tr>
      </Thead>
      <Tbody>
        {virtualNetworks.map((vn) => {
          const name = getVirtualNetworkName(vn);
          const natGatewayWithAddress = natGatewaysByVirtualNetworkId[vn.id];
          const subnetCount = subnetCountByVirtualNetworkId[vn.id] || 0;
          const securityGroupCount = securityGroupCountByVirtualNetworkId[vn.id] || 0;
          const deleteGuard = virtualNetworkDeleteGuard(t, vn, {
            subnetCount,
            securityGroupCount,
            hasNatGateway: Boolean(natGatewayWithAddress),
          });

          return (
            <Tr key={vn.id}>
              <Td dataLabel={columnLabels.name}>
                <ResourceNameField
                  resource={vn}
                  title={name}
                  detailsUrl={`/networking/virtual-networks/${vn.id}`}
                  subTitle={isDefaultNetworkingResource(vn) ? <SystemManagedBadge /> : undefined}
                />
              </Td>
              <Td dataLabel={columnLabels.status}>
                <VirtualNetworkStatusLabel state={vn.status?.state} />
              </Td>
              <Td dataLabel={columnLabels.ipV4cidr}>
                <CidrDisplay ipv4Cidr={vn.spec?.ipv4Cidr} />
              </Td>
              <Td dataLabel={columnLabels.natGateway}>
                <VirtualNetworkLoadedField
                  unavailableAriaLabel={t('Failed to load NAT gateways')}
                  isLoading={natGatewaysLoading}
                  error={natGatewaysError}
                >
                  <NatGatewayField natGatewayWithAddress={natGatewayWithAddress} />
                </VirtualNetworkLoadedField>
              </Td>
              <Td dataLabel={columnLabels.subnets}>
                <VirtualNetworkCountLink
                  to={subnetsListPath(vn.id)}
                  count={subnetCount}
                  ariaLabel={t('View subnets for {{name}}', { name })}
                  unavailableAriaLabel={t('Failed to load subnets')}
                  isLoading={subnetsLoading}
                  error={subnetsError}
                />
              </Td>
              <Td dataLabel={columnLabels.securityGroups}>
                <VirtualNetworkCountLink
                  to={securityGroupsListPath(vn.id)}
                  count={securityGroupCount}
                  ariaLabel={t('View security groups for {{name}}', { name })}
                  unavailableAriaLabel={t('Failed to load security groups')}
                  isLoading={securityGroupsLoading}
                  error={securityGroupsError}
                />
              </Td>
              <Td dataLabel={columnLabels.project}>
                <ProjectPathLink
                  projectPath={vn.metadata?.project}
                  tenant={vn.metadata?.tenant}
                  projectsByPath={projectsByPath}
                />
              </Td>
              <Td dataLabel={columnLabels.created}>
                <Timestamp value={vn.metadata?.creationTimestamp} />
              </Td>
              <Td dataLabel={columnLabels.actions} isActionCell>
                <VirtualNetworkActionsMenu virtualNetwork={vn} deleteGuard={deleteGuard} />
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default VirtualNetworkTable;
