import { useState } from 'react';
import {
  Alert,
  Button,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { NotificationState, Notifications } from '@osac/types';
import {
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import { UNREAD_INBOX_FILTER } from '@osac/ui-components/components/Notification/notifications';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/**
 * Shared mark-all-as-read flow for the inbox page: fetch the unread set on
 * demand, then fan out spec.state updates and report the real outcome. A
 * failed refetch resolves rather than throws (react-query semantics), so it
 * must be detected explicitly instead of surfacing as a green toast with an
 * empty batch.
 */
export const useMarkAllAsRead = (activeFilter?: string) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [isPending, setIsPending] = useState(false);
  const [isOpen, setIsOpen] = useState(false);

  const updateResource = useUpdateResource(Notifications);
  // Mark only unread rows that match the active filter. Without a filter this
  // is the whole inbox.
  const unreadFilter = activeFilter
    ? `(${activeFilter}) && (${UNREAD_INBOX_FILTER})`
    : UNREAD_INBOX_FILTER;
  const allUnreadQuery = useListAllResources(Notifications, unreadFilter, {
    enabled: false,
  });
  // Cheap server-side unread count for the dialog copy and the button's
  // disabled state; the fan-out uses the full list from allUnreadQuery.
  const unreadCountQuery = useListResource(Notifications, {
    filter: unreadFilter,
    limit: 1,
  });
  const unreadCount = unreadCountQuery.data?.total ?? 0;
  const unreadCountLoading = unreadCountQuery.isLoading;
  const unreadCountError = unreadCountQuery.error ?? undefined;
  // A failed refetch resolves rather than throws; surface it in the dialog.
  const error = allUnreadQuery.error ? getErrorMessage(allUnreadQuery.error) : undefined;

  const open = () => setIsOpen(true);
  const close = () => {
    setIsOpen(false);
  };

  const confirm = async () => {
    setIsPending(true);
    const result = await allUnreadQuery.refetch();
    if (result.error) {
      setIsPending(false);
      return;
    }
    const items = result.data?.items ?? [];
    const results = await Promise.allSettled(
      items.map((item) =>
        updateResource.mutateAsync({
          object: { id: item.id, spec: { state: NotificationState.READ } },
        }),
      ),
    );
    const failures = results.filter(
      (outcome): outcome is PromiseRejectedResult => outcome.status === 'rejected',
    );
    const succeeded = results.length - failures.length;
    if (failures.length === 0) {
      addToast({
        variant: 'success',
        title: t('Marked {{count}} as read', { count: succeeded }),
      });
    } else {
      addToast({
        variant: 'danger',
        title: t('Marked {{succeeded}} as read, {{failed}} failed', {
          succeeded,
          failed: failures.length,
        }),
        description: getErrorMessage(failures[0].reason),
      });
    }
    setIsPending(false);
    setIsOpen(false);
  };

  return {
    unreadCount,
    unreadCountLoading,
    unreadCountError,
    isOpen,
    isPending,
    error,
    open,
    close,
    confirm,
  };
};

export const MarkAllAsReadDialog = ({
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
    <Modal
      variant="small"
      isOpen
      onClose={isPending ? undefined : onClose}
      aria-labelledby="mark-all-read-title"
    >
      <ModalHeader title={t('Mark all as read?')} labelId="mark-all-read-title" />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            <p>{t('Mark all {{count}} unread notifications as read?', { count: unreadCount })}</p>
          </StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to load unread notifications')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button variant="primary" onClick={onConfirm} isDisabled={isPending} isLoading={isPending}>
          {t('Mark all as read')}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};
