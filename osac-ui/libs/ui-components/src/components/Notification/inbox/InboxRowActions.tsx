import { type Notification } from '@osac/types';
import ActionsMenu from '@osac/ui-components/components/Primitives/ActionsMenu';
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
  const { actions, deleteModal } = useNotificationRowActions(notification, { onViewDetails });
  const spec = notification.spec;

  return (
    <>
      <ActionsMenu ariaLabel={t('Actions for {{name}}', { name: spec?.title })} actions={actions} />
      {deleteModal}
    </>
  );
};

export default InboxRowActions;
