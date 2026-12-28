import { type NATGateway } from '@osac/types';

import { useDeleteNatGateway } from './networking';
import { useTranslation } from '../../hooks/useTranslation';
import DeleteResourceModal from '../Resource/DeleteResourceModal';

export interface DetachNatGatewayModalProps {
  natGateway: NATGateway;
  onClose: () => void;
}

export const DetachNatGatewayModal = ({ natGateway, onClose }: DetachNatGatewayModalProps) => {
  const { t } = useTranslation();
  const deleteNatGateway = useDeleteNatGateway();

  return (
    <DeleteResourceModal
      resourceName={natGateway.metadata?.name ?? natGateway.id}
      label={t(
        'This removes outbound internet access provided by {{name}} from the virtual network.',
        { name: natGateway.metadata?.name ?? natGateway.id },
      )}
      errorLabel={t('Failed to delete NAT gateway')}
      onClose={onClose}
      onSuccess={onClose}
      mutation={deleteNatGateway}
      variables={{ id: natGateway.id }}
    />
  );
};
