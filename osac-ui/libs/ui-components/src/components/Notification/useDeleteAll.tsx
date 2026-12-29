import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';

import { type Notification, Notifications } from '@osac/types';
import { useApiFetch } from '@osac/ui-components/api/api-context';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useInvalidateServiceQueries, useListResource } from '@osac/ui-components/api/use-resource';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/**
 * Shared delete-all flow for the notification drawer: one bulk Delete
 * carrying the caller's deletable rows as its filter. The server applies it
 * within the caller's visibility and reports the count, which drives the
 * toast. Callers pass the recipient guard (myRowsListFilter) so masters never
 * match, exactly like the inbox's useMarkAllAsRead. The bulk request is a
 * custom RPC — it lives on the filter and the response count, not on the
 * single-object delete the generic useDeleteResource hook sends.
 */
export const useDeleteAll = (activeFilter?: CelFilter<Notification>) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [isOpen, setIsOpen] = useState(false);
  const client = useApiFetch(Notifications);
  const invalidateService = useInvalidateServiceQueries();

  // Cheap server-side count for the dialog copy and the kebab's presence;
  // deleting uses the same filter in one bulk delete.
  const deletableCountQuery = useListResource(Notifications, {
    filter: activeFilter,
    limit: 1,
  });
  const deletableCount = deletableCountQuery.data?.total ?? 0;

  const deleteAll = useMutation({
    // Bulk mode: the filter selects every deletable row, so no id is sent.
    mutationFn: () => client.delete({ filter: activeFilter }),
    onSuccess: async (response) => {
      await invalidateService(Notifications);
      addToast({
        variant: 'success',
        title: t('Deleted {{count}} notifications', { count: response.count }),
      });
      setIsOpen(false);
    },
  });

  const open = () => {
    // A failed confirm keeps its error in the mutation state; a fresh dialog
    // must not inherit it.
    deleteAll.reset();
    setIsOpen(true);
  };
  const close = () => setIsOpen(false);

  const confirm = () => deleteAll.mutate();

  // Pending and error state come from the mutation object, not local state.
  return {
    deletableCount,
    isOpen,
    isPending: deleteAll.isPending,
    error: deleteAll.error ? getErrorMessage(deleteAll.error) : undefined,
    open,
    close,
    confirm,
  };
};
