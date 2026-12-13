import { Alert, Button, Content } from '@patternfly/react-core';
import { PlusCircleIcon } from '@patternfly/react-icons/dist/esm/icons/plus-circle-icon';

import { type NATGateway, NATGatewayState } from '@osac/types';
import { isDefaultNetworkingResource } from '@osac/ui-components/api/v1/networking';
import DeleteResourceButton from '@osac/ui-components/components/Resource/DeleteResourceButton';

import NatGatewayField from './NatGatewayField';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { defaultResourceDeleteReason } from '../../utils/networking';

interface VirtualNetworkNatGatewayRowProps {
  natGateway?: NATGateway;
  natAddress?: string;
  isLoading?: boolean;
  error?: unknown;
  onAttach: () => void;
  onDetach: (natGateway: NATGateway) => void;
}

/** The NAT gateway row of the virtual network inventory, with attach and detach. */
const VirtualNetworkNatGatewayRow = ({
  natGateway,
  natAddress,
  isLoading = false,
  error,
  onAttach,
  onDetach,
}: VirtualNetworkNatGatewayRowProps) => {
  const { t } = useTranslation();

  if (isLoading) {
    return <Content component="p">{t('Loading NAT gateway...')}</Content>;
  }

  if (error) {
    return (
      <Alert variant="danger" isInline title={t('Failed to load NAT gateway')}>
        {getErrorMessage(error)}
      </Alert>
    );
  }

  if (!natGateway) {
    return (
      <>
        <Content component="p">—</Content>
        <Button variant="link" isInline icon={<PlusCircleIcon />} onClick={onAttach}>
          {t('Create NAT gateway')}
        </Button>
      </>
    );
  }

  const isDeleting = natGateway.status?.state === NATGatewayState.NAT_GATEWAY_STATE_DELETING;
  const isDefault = isDefaultNetworkingResource(natGateway);
  const canDetach = !isDeleting && !isDefault;
  const detachReason = isDefault
    ? defaultResourceDeleteReason(t)
    : isDeleting
      ? t('This NAT gateway is being deleted.')
      : undefined;

  return (
    <>
      <NatGatewayField natGatewayWithAddress={{ natGateway, address: natAddress }} showAddress />
      <DeleteResourceButton
        variant="link"
        isInline
        canDelete={canDetach}
        disabledReason={detachReason}
        onClick={() => {
          if (canDetach) {
            onDetach(natGateway);
          }
        }}
      >
        {t('Detach')}
      </DeleteResourceButton>
    </>
  );
};

export default VirtualNetworkNatGatewayRow;
