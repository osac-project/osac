import type { ReactNode } from 'react';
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

interface NotificationConfirmDialogProps {
  title: string;
  /** Visible body, usually a <p> explaining the destructive action. */
  children: ReactNode;
  /** Danger inline alert content when the confirm path failed. */
  errorTitle?: string;
  error?: string;
  confirmLabel: string;
  /** Confirm-button styling. Real deletes stay danger; dismissals pass primary. */
  confirmVariant?: 'primary' | 'danger';
  isPending: boolean;
  confirmDisabled?: boolean;
  onConfirm: () => void;
  onClose: () => void;
}

/** Shared small confirm dialog for destructive bulk notification actions. */
export const NotificationConfirmDialog = ({
  title,
  children,
  errorTitle,
  error,
  confirmLabel,
  confirmVariant = 'danger',
  isPending,
  confirmDisabled = false,
  onConfirm,
  onClose,
}: NotificationConfirmDialogProps) => {
  const { t } = useTranslation();
  const labelId = `${title.replace(/\s+/g, '-').toLowerCase()}-title`;

  return (
    <Modal
      variant="small"
      isOpen
      onClose={isPending ? undefined : onClose}
      aria-labelledby={labelId}
    >
      <ModalHeader title={title} labelId={labelId} />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>{children}</StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={errorTitle ?? t('Something went wrong')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button
          variant={confirmVariant}
          onClick={onConfirm}
          isDisabled={isPending || confirmDisabled}
          isLoading={isPending}
        >
          {confirmLabel}
        </Button>
        <Button variant="link" onClick={onClose} isDisabled={isPending}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default NotificationConfirmDialog;
