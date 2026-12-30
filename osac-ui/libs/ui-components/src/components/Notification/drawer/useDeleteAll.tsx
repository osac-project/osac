import { useState } from 'react';

import { type Notification, Notifications } from '@osac/types';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useDeleteResource, useListResource } from '@osac/ui-components/api/use-resource';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/** Deletes every notification the caller can see, in one bulk call. */
export const useDeleteAll = (activeFilter?: CelFilter<Notification>) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [isOpen, setIsOpen] = useState(false);

  const deletableCountQuery = useListResource(Notifications, {
    filter: activeFilter,
    limit: 1,
  });
  const deletableCount = deletableCountQuery.data?.total ?? 0;

  const deleteAll = useDeleteResource(Notifications, {
    onSuccess: async (response) => {
      addToast({
        variant: 'success',
        title: t('Deleted {{count}} notifications', { count: response.count }),
      });
      setIsOpen(false);
    },
  });

  const open = () => {
    // Clear the last error so a fresh dialog does not show it.
    deleteAll.reset();
    setIsOpen(true);
  };
  const close = () => setIsOpen(false);

  const confirm = () => deleteAll.mutate({ filter: activeFilter });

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
