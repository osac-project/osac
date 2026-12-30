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
import type { ReactNode } from 'react';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface BulkConfirmDialogProps {
  count: number;
  isPending: boolean;
  error?: string;
  /** Stable DOM id base for the title label, e.g. 'mark-all-as-read-dialog'. */
  idPrefix: string;
  title: string;
  body: ReactNode;
  confirmLabel: string;
  failureTitle: string;
  onConfirm: () => void;
  onClose: () => void;
}

const BulkConfirmDialog = ({
  count,
  isPending,
  error,
  idPrefix,
  title,
  body,
  confirmLabel,
  failureTitle,
  onConfirm,
  onClose,
}: BulkConfirmDialogProps) => {
  const { t } = useTranslation();

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen
      onClose={isPending ? undefined : onClose}
      aria-labelledby={`${idPrefix}-title`}
    >
      <ModalHeader title={title} labelId={`${idPrefix}-title`} />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>{body}</StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={failureTitle}>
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
          isDisabled={isPending || count === 0}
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

export default BulkConfirmDialog;
