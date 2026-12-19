import { useEffect, useState } from 'react';
import {
  Alert,
  Button,
  ClipboardCopy,
  Content,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { getErrorMessage } from '@osac/ui-components/utils/error';

import { useTranslation } from '../../hooks/useTranslation';

interface SigningSecretDialogProps {
  secret: string;
  onDone: () => void;
}

/** Shown exactly once after creating a subscription; the secret is never retrievable again. */
const SigningSecretDialog = ({ secret, onDone }: SigningSecretDialogProps) => {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);
  const [copyError, setCopyError] = useState<string>();

  useEffect(() => {
    if (!copied) {
      return undefined;
    }
    const timeout = setTimeout(() => setCopied(false), 2000);
    return () => clearTimeout(timeout);
  }, [copied]);

  const handleCopy = async () => {
    setCopyError(undefined);
    try {
      await navigator.clipboard.writeText(secret);
      setCopied(true);
    } catch (error) {
      setCopied(false);
      setCopyError(getErrorMessage(error));
    }
  };

  return (
    <Modal variant="medium" isOpen aria-label={t('Save your signing secret')}>
      <ModalHeader title={t('Save your signing secret')} />
      <ModalBody>
        <Stack hasGutter>
          <StackItem>
            <Label color="orange" isCompact>
              {t('This is the only time the signing secret is shown.')}
            </Label>
          </StackItem>
          <StackItem>
            <Content component="p">
              {t('Store it somewhere safe. You need it to verify webhook signatures.')}
            </Content>
          </StackItem>
          <StackItem>
            <ClipboardCopy
              isReadOnly
              hoverTip={t('Copy')}
              clickTip={t('Copied')}
              copyAriaLabel={copied ? t('Copied') : t('Copy')}
              textAriaLabel={t('Signing secret')}
              onCopy={() => {
                void handleCopy();
              }}
            >
              {secret}
            </ClipboardCopy>
          </StackItem>
          {!!copyError && (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to copy the signing secret')}>
                {copyError}
              </Alert>
            </StackItem>
          )}
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button variant="primary" onClick={onDone}>
          {t('I saved it')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default SigningSecretDialog;
