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

export const ClearAllDialog = ({
  isPending,
  error,
  onConfirm,
  onClose,
}: {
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
      aria-labelledby="notification-center-clear-all-title"
    >
      <ModalHeader
        title={t('Clear all?')}
        titleIconVariant="warning"
        labelId="notification-center-clear-all-title"
      />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            <p>
              {t(
                'This dismisses every notification in your inbox and any announcements you can manage. This cannot be undone.',
              )}
            </p>
          </StackItem>
          {error ? (
            <StackItem>
              <Alert variant="danger" title={t('Failed to load notifications')} isInline>
                {error}
              </Alert>
            </StackItem>
          ) : null}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button variant="danger" isDisabled={isPending} isLoading={isPending} onClick={onConfirm}>
          {t('Clear all')}
        </Button>
        <Button variant="link" isDisabled={isPending} onClick={onClose}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};
