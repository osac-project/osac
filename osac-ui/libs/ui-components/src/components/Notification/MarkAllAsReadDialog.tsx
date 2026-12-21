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

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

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
            <p>
              {t('Mark {{count}} matching unread notifications as read?', { count: unreadCount })}
            </p>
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
