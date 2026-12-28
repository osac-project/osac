import { Secrets as PublicSecrets, Secret } from '@osac/types';
import { Secrets as PrivateSecrets } from '@osac/types/private';
import { useDeleteResource } from '@osac/ui-components/api/use-resource';
import { useSession } from '@osac/ui-components/hooks/use-session';

import { useTranslation } from '../../hooks/useTranslation';
import DeleteResourceModal from '../Resource/DeleteResourceModal';

interface SecretDeleteModalProps {
  secret: Secret;
  onClose: VoidFunction;
  onSuccess: VoidFunction;
}

const SecretDeleteModal = ({ secret, onClose, onSuccess }: SecretDeleteModalProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const publicDeleteSecret = useDeleteResource(PublicSecrets);
  const privateDeleteSecret = useDeleteResource(PrivateSecrets);
  const deleteSecret = role === 'admin' ? privateDeleteSecret : publicDeleteSecret;

  return (
    <DeleteResourceModal
      resourceName={secret.metadata?.name || ''}
      label={t('This permanently deletes the secret. This action cannot be undone.')}
      errorLabel={t('Failed to delete secret')}
      onClose={onClose}
      onSuccess={onSuccess}
      mutation={deleteSecret}
      variables={{ id: secret.id }}
    />
  );
};

export default SecretDeleteModal;
