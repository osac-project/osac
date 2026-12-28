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

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const markAllAsReadDialogIds = {
  title: 'mark-all-as-read-dialog-title',
} as const;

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
      aria-labelledby={markAllAsReadDialogIds.title}
    >
      <ModalHeader title={t('Mark all as read?')} labelId={markAllAsReadDialogIds.title} />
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
