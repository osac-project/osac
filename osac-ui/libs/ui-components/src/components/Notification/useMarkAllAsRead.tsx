import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';

import { type Notification, NotificationState, Notifications } from '@osac/types';
import { useApiFetch } from '@osac/ui-components/api/api-context';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useInvalidateServiceQueries, useListResource } from '@osac/ui-components/api/use-resource';
import { unreadInboxFilter } from '@osac/ui-components/components/Notification/notifications';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/**
 * Shared mark-all-as-read flow for the inbox page: one bulk Update carrying
 * the unread predicate as its filter, with only spec.state masked. The server
 * applies it to every row the caller could list and reports the count, which
 * drives the toast. The bulk request is a custom RPC — it lives on the filter
 * and the response count, not on the single-object update the generic
 * useUpdateResource hook builds.
 */
export const useMarkAllAsRead = (activeFilter?: CelFilter<Notification>) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [isOpen, setIsOpen] = useState(false);
  const client = useApiFetch(Notifications);
  const invalidateService = useInvalidateServiceQueries();

  // Cheap server-side unread count for the dialog copy and the button's
  // disabled state; marking uses the same filter in one bulk update.
  const filter = unreadInboxFilter(activeFilter);
  const unreadCountQuery = useListResource(Notifications, {
    filter,
    limit: 1,
  });
  const unreadCount = unreadCountQuery.data?.total ?? 0;
  const unreadCountLoading = unreadCountQuery.isLoading;
  const unreadCountError = unreadCountQuery.error ?? undefined;

  const markAllAsRead = useMutation({
    mutationFn: () =>
      client.update({
        filter,
        object: { spec: { state: NotificationState.READ } },
        updateMask: { paths: ['spec.state'] },
      }),
    onSuccess: async (response) => {
      await invalidateService(Notifications);
      addToast({
        variant: 'success',
        title: t('Marked {{count}} as read', { count: response.count }),
      });
      setIsOpen(false);
    },
  });

  const open = () => setIsOpen(true);
  const close = () => setIsOpen(false);

  const confirm = () => markAllAsRead.mutate();

  return {
    unreadCount,
    unreadCountLoading,
    unreadCountError,
    isOpen,
    isPending: markAllAsRead.isPending,
    error: markAllAsRead.error ? getErrorMessage(markAllAsRead.error) : undefined,
    open,
    close,
    confirm,
  };
};
