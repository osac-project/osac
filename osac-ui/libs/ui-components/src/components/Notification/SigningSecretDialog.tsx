import {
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

import { useTranslation } from '../../hooks/useTranslation';

interface SigningSecretDialogProps {
  secret: string;
  onDone: () => void;
}

/** Shown exactly once after creating a subscription; the secret is never retrievable again. */
const SigningSecretDialog = ({ secret, onDone }: SigningSecretDialogProps) => {
  const { t } = useTranslation();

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
              copyAriaLabel={t('Copy')}
              textAriaLabel={t('Signing secret')}
            >
              {secret}
            </ClipboardCopy>
          </StackItem>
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
