import { type Notification, NotificationState } from '@osac/types';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { useNotificationRowActions } from './useNotificationRowActions';

const InboxRowActions = ({
  notification,
  onViewDetails,
}: {
  notification: Notification;
  onViewDetails: () => void;
}) => {
  const { t } = useTranslation();
  const { canDelete, canMarkRead, canMarkUnread, markState, requestDelete, deleteModal } =
    useNotificationRowActions(notification);
  const spec = notification.spec;

  const actions: Action[] = [{ label: t('View details'), onClick: onViewDetails }];
  if (canMarkRead) {
    actions.push({
      label: t('Mark as read'),
      onClick: () => markState(NotificationState.READ),
    });
  }
  if (canMarkUnread) {
    actions.push({
      label: t('Mark as unread'),
      onClick: () => markState(NotificationState.UNREAD),
    });
  }
  if (canDelete) {
    actions.push({ label: t('Delete'), onClick: requestDelete });
  }

  return (
    <>
      <ActionsMenu ariaLabel={t('Actions for {{name}}', { name: spec?.title })} actions={actions} />
      {deleteModal}
    </>
  );
};

export default InboxRowActions;
