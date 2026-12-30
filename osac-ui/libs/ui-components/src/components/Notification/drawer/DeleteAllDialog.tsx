import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import BulkConfirmDialog from '../BulkConfirmDialog';

const DeleteAllDialog = ({
  deletableCount,
  isPending,
  error,
  onConfirm,
  onClose,
}: {
  deletableCount: number;
  isPending: boolean;
  error?: string;
  onConfirm: () => void;
  onClose: () => void;
}) => {
  const { t } = useTranslation();

  return (
    <BulkConfirmDialog
      count={deletableCount}
      isPending={isPending}
      error={error}
      idPrefix="delete-all-dialog"
      title={t('Delete all?')}
      body={
        <p>
          {t('Delete {{count}} notifications? This removes them only for you.', {
            count: deletableCount,
          })}
        </p>
      }
      confirmLabel={t('Delete all')}
      failureTitle={t('Failed to delete all notifications')}
      onConfirm={onConfirm}
      onClose={onClose}
    />
  );
};

export default DeleteAllDialog;
