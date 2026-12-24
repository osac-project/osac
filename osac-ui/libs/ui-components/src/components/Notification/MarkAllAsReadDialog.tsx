import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import NotificationConfirmDialog from './NotificationConfirmDialog';

const MarkAllAsReadDialog = ({
  unreadCount,
  isPending,
  error,
  onConfirm,
  onClose,
}: {
  unreadCount: number;
  isPending: boolean;
  error?: string;
  onConfirm: () => void;
  onClose: () => void;
}) => {
  const { t } = useTranslation();

  return (
    <NotificationConfirmDialog
      title={t('Mark all as read?')}
      error={error}
      errorTitle={t('Failed to load unread notifications')}
      confirmLabel={t('Mark all as read')}
      confirmVariant="primary"
      isPending={isPending}
      confirmDisabled={unreadCount === 0}
      onConfirm={onConfirm}
      onClose={onClose}
    >
      <p>{t('Mark {{count}} matching unread notifications as read?', { count: unreadCount })}</p>
    </NotificationConfirmDialog>
  );
};

export default MarkAllAsReadDialog;
