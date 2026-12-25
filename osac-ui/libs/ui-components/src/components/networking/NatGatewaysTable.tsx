import { Link } from 'react-router-dom';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { ExternalIP, NATGateway, VirtualNetwork } from '@osac/types';

import NatGatewayActionsMenu from './NatGatewayActionsMenu';
import { NatGatewayStatusLabel } from './NatGatewayStatusLabel';
import { resourceDisplayName } from './networking';
import { virtualNetworkDetailsPath } from './subnet-list-utils';
import { useTranslation } from '../../hooks/useTranslation';
import { Timestamp } from '../Primitives/Timestamp';

const EMPTY_STATE = '—';

interface NatGatewaysTableProps {
  natGateways: readonly NATGateway[];
  networksById: ReadonlyMap<string, VirtualNetwork>;
  externalIpsById: Readonly<Record<string, ExternalIP>>;
}

/** Display the external IP address the gateway uses, as plain text. */
export const natGatewayExternalIpText = (
  natGateway: NATGateway,
  externalIpsById: Readonly<Record<string, ExternalIP>>,
): string => {
  const externalIpId = natGateway.spec?.externalIp?.id;
  const externalIp = externalIpId ? externalIpsById[externalIpId] : undefined;
  return (
    externalIp?.status?.address ||
    externalIp?.metadata?.name ||
    natGateway.spec?.externalIp?.name ||
    EMPTY_STATE
  );
};

const NatGatewaysTable = ({
  natGateways,
  networksById,
  externalIpsById,
}: NatGatewaysTableProps) => {
  const { t } = useTranslation();

  const columnLabels = {
    name: t('Name'),
    status: t('Status'),
    virtualNetwork: t('Virtual network'),
    externalIp: t('External IP'),
    project: t('Project'),
    created: t('Created'),
    actions: t('Actions'),
  };

  return (
    <Table aria-label={t('NAT gateways')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columnLabels.name}</Th>
          <Th>{columnLabels.status}</Th>
          <Th>{columnLabels.virtualNetwork}</Th>
          <Th>{columnLabels.externalIp}</Th>
          <Th>{columnLabels.project}</Th>
          <Th>{columnLabels.created}</Th>
          <Th aria-label={columnLabels.actions} />
        </Tr>
      </Thead>
      <Tbody>
        {natGateways.map((natGateway) => {
          const networkId = natGateway.spec?.virtualNetwork?.id ?? '';
          const network = networksById.get(networkId);

          return (
            <Tr key={natGateway.id}>
              <Td dataLabel={columnLabels.name}>{natGateway.metadata?.name ?? natGateway.id}</Td>
              <Td dataLabel={columnLabels.status}>
                <NatGatewayStatusLabel state={natGateway.status?.state} />
              </Td>
              <Td dataLabel={columnLabels.virtualNetwork}>
                {networkId ? (
                  <Link to={virtualNetworkDetailsPath(networkId)}>
                    {resourceDisplayName(network?.metadata, networkId)}
                  </Link>
                ) : (
                  EMPTY_STATE
                )}
              </Td>
              <Td dataLabel={columnLabels.externalIp}>
                {natGatewayExternalIpText(natGateway, externalIpsById)}
              </Td>
              <Td dataLabel={columnLabels.project}>{natGateway.metadata?.project || t('Root')}</Td>
              <Td dataLabel={columnLabels.created}>
                <Timestamp value={natGateway.metadata?.creationTimestamp} />
              </Td>
              <Td dataLabel={columnLabels.actions} isActionCell>
                <NatGatewayActionsMenu natGateway={natGateway} />
              </Td>
            </Tr>
          );
        })}
      </Tbody>
    </Table>
  );
};

export default NatGatewaysTable;
