import { type FocusEvent, useEffect, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  Flex,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
  TextInput,
  Tooltip,
} from '@patternfly/react-core';
import CopyIcon from '@patternfly/react-icons/dist/esm/icons/copy-icon';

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
            <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
              <TextInput
                readOnly
                value={secret}
                aria-label={t('Signing secret')}
                onFocus={(event: FocusEvent<HTMLInputElement>) => event.target.select()}
              />
              <Tooltip content={copied ? t('Copied') : t('Copy')}>
                <Button
                  variant="plain"
                  aria-label={copied ? t('Copied') : t('Copy')}
                  icon={<CopyIcon aria-hidden />}
                  onClick={() => void handleCopy()}
                />
              </Tooltip>
            </Flex>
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
