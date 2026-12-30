import { type ReactNode, useState } from 'react';

import { type Notification, NotificationKind, NotificationState, Notifications } from '@osac/types';
import { useDeleteResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface NotificationRowActionsOptions {
  /** Builds the shared kebab menu: View details first, then the gated actions. */
  onViewDetails?: () => void;
  /** Called after a delete succeeded. */
  onDeleted?: () => void;
}

/** The row actions shared by the inbox, the bell drawer, and the detail page;
 * every surface offers the same actions for the same row by construction. */
export const useNotificationRowActions = (
  notification: Notification,
  { onViewDetails, onDeleted }: NotificationRowActionsOptions = {},
) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [confirmDelete, setConfirmDelete] = useState(false);
  // Delete deletes the row; the SelfSubjectAccessReview for Notifications.delete
  // is the gate, so no role strings are consulted here.
  const { allowed: canDelete } = usePermissions(Notifications, 'delete');

  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const spec = notification.spec;
  // A master announcement (no recipient) belongs to its managing admin; every
  // other row, announcement copies included, is the caller's own.
  const isMasterAnnouncement =
    spec?.kind === NotificationKind.ANNOUNCEMENT && (spec?.recipientId ?? '') === '';
  // Every row the inbox and drawer list is markable: the queries scope to the
  // caller's own rows (myRowsListFilter), so the kind never gates read state.
  const canMarkRead = spec?.state === NotificationState.UNREAD;
  const canMarkUnread = spec?.state === NotificationState.READ;

  const markState = (state: NotificationState) => {
    updateResource.mutate(
      { object: { id: notification.id, spec: { state } } },
      {
        onError: (mutationError) => {
          addToast({
            title: t('Failed to update the notification {{title}}', { title: spec?.title }),
            variant: 'danger',
            description: getErrorMessage(mutationError),
          });
        },
      },
    );
  };

  const requestDelete = () => setConfirmDelete(true);

  const actions: Action[] = [];
  if (onViewDetails) {
    actions.push({ label: t('View details'), onClick: onViewDetails });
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
  }

  const deleteModal: ReactNode = confirmDelete ? (
    <DeleteResourceModal
      title={t('Delete notification?')}
      label={
        isMasterAnnouncement
          ? t('This deletes the announcement for everyone in its audience. This cannot be undone.')
          : t('This removes the notification only for you.')
      }
      errorLabel={t('Failed to delete the notification {{title}}', { title: spec?.title })}
      confirmLabel={t('Delete')}
      mutation={deleteResource}
      variables={{ id: notification.id }}
      onClose={() => setConfirmDelete(false)}
      onSuccess={() => {
        addToast({ title: t('Notification deleted'), variant: 'success' });
        setConfirmDelete(false);
        onDeleted?.();
      }}
    />
  ) : null;

  return {
    canDelete,
    canMarkRead,
    canMarkUnread,
    markState,
    requestDelete,
    deleteModal,
    actions,
  };
};
