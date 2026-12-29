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

const deleteAllDialogIds = {
  title: 'delete-all-dialog-title',
} as const;

const DeleteAllDialog = ({
  deletableCount,
  isPending,
  error,
  onConfirm,
  onClose,
}: {
  deletableCount: number;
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
      aria-labelledby={deleteAllDialogIds.title}
    >
      <ModalHeader title={t('Delete all?')} labelId={deleteAllDialogIds.title} />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            <p>
              {t('Delete {{count}} notifications? This removes them only for you.', {
                count: deletableCount,
              })}
            </p>
          </StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to delete all notifications')}>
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
          isDisabled={isPending || deletableCount === 0}
          isLoading={isPending}
        >
          {t('Delete all')}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default DeleteAllDialog;
