import { type ComputeInstance, ComputeInstances } from '@osac/types';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal.tsx';

import { useDeleteResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';

interface VmDeleteConfirmModalProps {
  vm: ComputeInstance;
  onClose: () => void;
  onSuccess: () => void;
}

const VmDeleteConfirmModal = ({ vm, onClose, onSuccess }: VmDeleteConfirmModalProps) => {
  const { t } = useTranslation();
  const deleteVm = useDeleteResource(ComputeInstances);
  const name = vm.metadata?.name ?? vm.id;
  const volumeCount = vm.status?.volumes?.length ?? 0;

  const label =
    volumeCount > 0 ? (
      <>
        {t('This permanently deletes the compute instance.')}{' '}
        {t('This also permanently deletes {{count}} attached disk.', { count: volumeCount })}{' '}
        {t('This action cannot be undone.')}
      </>
    ) : (
      t('This permanently deletes the compute instance. This action cannot be undone.')
    );

  return (
    <DeleteResourceModal
      resourceName={name}
      label={label}
      errorLabel={t('Failed to delete compute instance')}
      onClose={onClose}
      onSuccess={onSuccess}
      mutation={deleteVm}
      variables={{ id: vm.id }}
    />
  );
};

export default VmDeleteConfirmModal;
