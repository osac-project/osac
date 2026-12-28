import { Link } from 'react-router-dom';
import {
  CardBody,
  CardFooter,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
} from '@patternfly/react-core';
import { RhUiNetworkIcon } from '@patternfly/react-icons/dist/esm/icons/rh-ui-network-icon';

import type { ExternalIP, NATGateway, VirtualNetwork } from '@osac/types';

import NatGatewayActionsMenu from './NatGatewayActionsMenu';
import { natGatewayExternalIpText } from './NatGatewaysTable';
import { NatGatewayStatusLabel } from './NatGatewayStatusLabel';
import { resourceDisplayName } from './networking';
import { virtualNetworkDetailsPath } from './subnet-list-utils';
import { useTranslation } from '../../hooks/useTranslation';
import ListPageCard from '../Page/ListPageCard';
import OsacCardFooterRow from '../Primitives/OsacCardFooterRow';
import { Timestamp } from '../Primitives/Timestamp';

interface NatGatewayListCardProps {
  natGateway: NATGateway;
  network?: VirtualNetwork;
  externalIpsById: Readonly<Record<string, ExternalIP>>;
}

const NatGatewayListCard = ({ natGateway, network, externalIpsById }: NatGatewayListCardProps) => {
  const { t } = useTranslation();
  const networkId = natGateway.spec?.virtualNetwork?.id ?? '';

  return (
    <ListPageCard
      title={natGateway.metadata?.name ?? natGateway.id}
      icon={<RhUiNetworkIcon />}
      statusLabel={<NatGatewayStatusLabel state={natGateway.status?.state} />}
      actionMenu={<NatGatewayActionsMenu natGateway={natGateway} />}
    >
      <CardBody>
        <DescriptionList isCompact isHorizontal>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Virtual network')}</DescriptionListTerm>
            <DescriptionListDescription>
              {networkId ? (
                <Link to={virtualNetworkDetailsPath(networkId)}>
                  {resourceDisplayName(network?.metadata, networkId)}
                </Link>
              ) : (
                '—'
              )}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('External IP')}</DescriptionListTerm>
            <DescriptionListDescription>
              {natGatewayExternalIpText(natGateway, externalIpsById)}
            </DescriptionListDescription>
          </DescriptionListGroup>
          <DescriptionListGroup>
            <DescriptionListTerm>{t('Project')}</DescriptionListTerm>
            <DescriptionListDescription>
              {natGateway.metadata?.project || t('Root')}
            </DescriptionListDescription>
          </DescriptionListGroup>
        </DescriptionList>
      </CardBody>
      <Divider />
      <CardFooter>
        <OsacCardFooterRow
          term={t('Created')}
          description={<Timestamp value={natGateway.metadata?.creationTimestamp} />}
        />
      </CardFooter>
    </ListPageCard>
  );
};

export default NatGatewayListCard;
