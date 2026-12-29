import { type NATGateway } from '@osac/types';

import { useDeleteNatGateway } from './networking';
import { useTranslation } from '../../hooks/useTranslation';
import DeleteResourceModal from '../Resource/DeleteResourceModal';

interface NatGatewayDeleteModalProps {
  natGateway: NATGateway;
  onClose: () => void;
  onSuccess: () => void;
}

const NatGatewayDeleteModal = ({ natGateway, onClose, onSuccess }: NatGatewayDeleteModalProps) => {
  const { t } = useTranslation();
  const deleteNatGateway = useDeleteNatGateway();

  return (
    <DeleteResourceModal
      resourceName={natGateway.metadata?.name ?? ''}
      label={t(
        'This removes the NAT gateway and the outbound access it provides. The external IP is retained and can be reused. This action cannot be undone.',
      )}
      errorLabel={t('Failed to delete NAT gateway')}
      onClose={onClose}
      onSuccess={onSuccess}
      mutation={deleteNatGateway}
      variables={{ id: natGateway.id }}
    />
  );
};

export default NatGatewayDeleteModal;
