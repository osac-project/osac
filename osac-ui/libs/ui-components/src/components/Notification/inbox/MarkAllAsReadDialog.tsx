import { useState } from 'react';
import {
  Alert,
  Button,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { type Notification, NotificationState, Notifications } from '@osac/types';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useListResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

/** Mark-all-as-read flow: the caller passes the complete bulk predicate
 * (markAllAsReadFilter), one bulk Update carries it, and the toast reports the
 * server's count. The unread count query shares the filter, so the counts agree. */
export const useMarkAllAsRead = (filter: CelFilter<Notification>) => {
  const { t } = useTranslation();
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
    onSuccess: async () => {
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
    <Modal
      variant={ModalVariant.small}
      isOpen
      onClose={isPending ? undefined : onClose}
      aria-labelledby="mark-all-as-read-dialog-title"
    >
      <ModalHeader title={t('Mark all as read?')} labelId="mark-all-as-read-dialog-title" />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            <p>
              {t('Mark {{count}} matching unread notifications as read?', { count: unreadCount })}
            </p>
          </StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to mark all as read')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button
          variant="primary"
          onClick={onConfirm}
          isDisabled={isPending || unreadCount === 0}
          isLoading={isPending}
        >
          {t('Mark all as read')}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default MarkAllAsReadDialog;
