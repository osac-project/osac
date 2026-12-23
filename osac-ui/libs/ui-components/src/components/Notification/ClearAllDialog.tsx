import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import NotificationConfirmDialog from './NotificationConfirmDialog';

const ClearAllDialog = ({
  isPending,
  error,
  onConfirm,
  onClose,
}: {
  isPending: boolean;
  error?: string;
  onConfirm: () => void;
  onClose: () => void;
}) => {
  const { t } = useTranslation();

  return (
    <NotificationConfirmDialog
      title={t('Dismiss all?')}
      error={error}
      errorTitle={t('Failed to dismiss notifications')}
      confirmLabel={t('Dismiss all')}
      confirmDisabled={isPending}
      isPending={isPending}
      onConfirm={onConfirm}
      onClose={onClose}
    >
      <p>
        {t(
          'This dismisses every notification in your inbox and any announcements you can manage. This cannot be undone.',
        )}
      </p>
    </NotificationConfirmDialog>
  );
};

export default ClearAllDialog;
