import { Link } from 'react-router-dom';
import {
  Button,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Flex,
  FlexItem,
  Popover,
} from '@patternfly/react-core';

import { NAT_GATEWAYS_CREATE_PATH } from '@osac/ui-components/components/networking/nat-gateway-list-utils';
import type { NatGatewayWithAddress } from '@osac/ui-components/components/networking/networking';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';

import { NatGatewayStatusLabel } from './NatGatewayStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';

interface NatGatewayFieldProps {
  natGatewayWithAddress?: NatGatewayWithAddress;
  /** Show the external address underneath the name, as the details inventory does. */
  showAddress?: boolean;
  /**
   * Show the empty state with a create link when no NAT gateway is attached.
   * Only the details page passes this; the list views keep the plain dash.
   */
  showCreateLink?: boolean;
}

const NatGatewayField = ({
  natGatewayWithAddress,
  showAddress = false,
  showCreateLink = false,
}: NatGatewayFieldProps) => {
  const { t } = useTranslation();
  const natGateway = natGatewayWithAddress?.natGateway;
  const address = natGatewayWithAddress?.address;

  if (!natGateway) {
    if (!showCreateLink) {
      return <Content component="p">—</Content>;
    }
    return (
      <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
        <FlexItem>{t('Not configured')}</FlexItem>
        <FlexItem>
          <Link to={NAT_GATEWAYS_CREATE_PATH}>{t('Create NAT gateway')}</Link>
        </FlexItem>
      </Flex>
    );
  }

  const name = natGateway.metadata?.name ?? natGateway.id;

  return (
    <>
      <Flex alignItems={{ default: 'alignItemsCenter' }} spaceItems={{ default: 'spaceItemsSm' }}>
        <FlexItem>
          <Popover
            aria-label={t('NAT gateway details')}
            minWidth="22rem"
            bodyContent={
              <DescriptionList isCompact isHorizontal>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('External IP')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <code>{address ?? '—'}</code>
                  </DescriptionListDescription>
                </DescriptionListGroup>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Status')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <NatGatewayStatusLabel state={natGateway.status?.state} />
                  </DescriptionListDescription>
                </DescriptionListGroup>
                {natGateway.status?.message ? (
                  <DescriptionListGroup>
                    <DescriptionListTerm>{t('Message')}</DescriptionListTerm>
                    <DescriptionListDescription>
                      {natGateway.status.message}
                    </DescriptionListDescription>
                  </DescriptionListGroup>
                ) : null}
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Created')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Timestamp value={natGateway.metadata?.creationTimestamp} />
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            }
            position="right"
          >
            <Button variant="link" isInline aria-label={t('View NAT gateway {{name}}', { name })}>
              {name}
            </Button>
          </Popover>
        </FlexItem>
        <FlexItem>
          <NatGatewayStatusLabel state={natGateway.status?.state} />
        </FlexItem>
      </Flex>
      {showAddress ? (
        <Content component="p">
          <code>{address ?? '—'}</code>
        </Content>
      ) : null}
    </>
  );
};

export default NatGatewayField;
