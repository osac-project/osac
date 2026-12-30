import { useState } from 'react';

import { type Notification, NotificationState, Notifications } from '@osac/types';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useListResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/** Mark-all-as-read flow: the caller passes the complete bulk predicate
 * (markAllAsReadFilter), one bulk Update carries it, and the toast reports the
 * server's count. The unread count query shares the filter, so the counts agree. */
export const useMarkAllAsRead = (filter: CelFilter<Notification>) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [isOpen, setIsOpen] = useState(false);

  // Cheap server-side unread count for the dialog copy and the button's
  // disabled state; marking uses the same filter in one bulk update.
  const unreadCountQuery = useListResource(Notifications, {
    filter,
    limit: 1,
  });
  const unreadCount = unreadCountQuery.data?.total ?? 0;
  const unreadCountLoading = unreadCountQuery.isLoading;
  const unreadCountError = unreadCountQuery.error ?? undefined;

  const updateResource = useUpdateResource(Notifications, {
    onSuccess: async (response) => {
      addToast({
        variant: 'success',
        title: t('Marked {{count}} as read', { count: response.count }),
      });
      setIsOpen(false);
    },
  });

  const open = () => setIsOpen(true);
  const close = () => setIsOpen(false);

  const confirm = () =>
    updateResource.mutate({
      filter,
      object: { spec: { state: NotificationState.READ } },
      updateMask: { paths: ['spec.state'] },
    });

  return {
    unreadCount,
    unreadCountLoading,
    unreadCountError,
    isOpen,
    isPending: updateResource.isPending,
    error: updateResource.error ? getErrorMessage(updateResource.error) : undefined,
    open,
    close,
    confirm,
  };
};
