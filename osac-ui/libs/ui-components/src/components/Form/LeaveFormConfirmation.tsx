import { useBlocker } from 'react-router-dom';
import {
  Button,
  Content,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { useTranslation } from '../../hooks/useTranslation';

interface LeaveFormConfirmationProps {
  /** Keep the exit blocked while the form is submitting, so a slow save cannot be abandoned. */
  blockWhileSubmitting?: boolean;
}

/**
 * Placed inside a <Formik> tree, blocks React Router navigation when the form is
 * dirty and not submitting, and shows a confirmation modal letting the user
 * either discard changes and proceed or stay on the page. With
 * `blockWhileSubmitting` the block also holds while the submit is in flight;
 * the only way out then is to wait for it to finish.
 */
const LeaveFormConfirmation = ({ blockWhileSubmitting = false }: LeaveFormConfirmationProps) => {
  const { t } = useTranslation();
  const { dirty, isSubmitting } = useFormikContext();

  const blocker = useBlocker(({ currentLocation, nextLocation }) => {
    return (
      (!isSubmitting || blockWhileSubmitting) &&
      dirty &&
      currentLocation.pathname !== nextLocation.pathname
    );
  });

  if (blocker.state !== 'blocked') {
    return null;
  }

  if (blockWhileSubmitting && isSubmitting) {
    return (
      <Modal isOpen variant="small" aria-labelledby="leave-form-title">
        <ModalHeader
          title={t('Saving in progress')}
          titleIconVariant="info"
          labelId="leave-form-title"
        />
        <ModalBody>
          <Content component="p">
            {t('Your changes are still being saved. Wait for the save to finish.')}
          </Content>
        </ModalBody>
        <ModalFooter>
          <Button variant="primary" onClick={() => blocker.reset?.()}>
            {t('Keep editing')}
          </Button>
        </ModalFooter>
      </Modal>
    );
  }

  return (
    <Modal isOpen variant="small" aria-labelledby="leave-form-title">
      <ModalHeader
        title={t('Discard unsaved changes?')}
        titleIconVariant="warning"
        labelId="leave-form-title"
      />
      <ModalBody>
        <Content component="p">
          {t('Are you sure you want to leave? Your entered data will be lost.')}
        </Content>
      </ModalBody>
      <ModalFooter>
        <Button variant="danger" onClick={() => blocker.proceed?.()}>
          {t('Discard and close')}
        </Button>
        <Button variant="link" onClick={() => blocker.reset?.()}>
          {t('Keep editing')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default LeaveFormConfirmation;
