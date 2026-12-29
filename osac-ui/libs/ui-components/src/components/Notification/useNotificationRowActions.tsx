import { type ReactNode, useState } from 'react';

import { type Notification, NotificationKind, NotificationState, Notifications } from '@osac/types';
import { useDeleteResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

interface NotificationRowActionsOptions {
  /** Called after a mark-read/unread update succeeded. */
  onUpdated?: () => void;
  /** Called after a dismiss succeeded. */
  onDismissed?: () => void;
}

/**
 * The row actions shared by every notification surface: the read-state
 * update mutation, the SSAR dismiss gate, the dismiss confirmation modal,
 * and their toasts and error paths. InboxTable and NotificationDetailModal
 * render this hook, so every surface offers the same actions for the same
 * row by construction.
 */
export const useNotificationRowActions = (
  notification: Notification,
  { onUpdated, onDismissed }: NotificationRowActionsOptions = {},
) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [confirmDismiss, setConfirmDismiss] = useState(false);
  // Dismiss deletes the row; the SelfSubjectAccessReview for Notifications.delete
  // is the gate, so no role strings are consulted here.
  const { allowed: canDismiss } = usePermissions(Notifications, 'delete');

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
        onSuccess: () => {
          addToast({
            // The single-object update confirms exactly the one row, so the
            // toast follows the bulk pattern ("Marked N notifications as
            // read") with the same count key.
            title:
              state === NotificationState.READ
                ? t('Marked {{count}} as read', { count: 1 })
                : t('Marked as unread'),
            variant: 'success',
          });
          onUpdated?.();
        },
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

  const dismissModal: ReactNode = confirmDismiss ? (
    <DeleteResourceModal
      resourceName={spec?.title}
      title={t('Dismiss notification?')}
      label={
        isMasterAnnouncement
          ? t('This deletes the announcement for everyone in its audience. This cannot be undone.')
          : t('This removes the notification only for you.')
      }
      errorLabel={t('Failed to dismiss the notification')}
      confirmLabel={t('Dismiss')}
      mutation={deleteResource}
      variables={{ id: notification.id }}
      onClose={() => setConfirmDismiss(false)}
      onSuccess={() => {
        addToast({ title: t('Notification dismissed'), variant: 'success' });
        setConfirmDismiss(false);
        onDismissed?.();
      }}
    />
  ) : null;

  return {
    canDismiss,
    canMarkRead,
    canMarkUnread,
    markState,
    markStatePending: updateResource.isPending,
    requestDismiss: () => setConfirmDismiss(true),
    dismissModal,
  };
};
