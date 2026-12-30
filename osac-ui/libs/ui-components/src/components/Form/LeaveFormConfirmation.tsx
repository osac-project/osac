import { useEffect, useRef } from 'react';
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

/** Blocks navigation while the form is dirty. A save in flight is never interruptible; the blocked exit resumes once it settles. */
const LeaveFormConfirmation = () => {
  const { t } = useTranslation();
  const { dirty, isSubmitting } = useFormikContext();
  const heldWhileSubmitting = useRef(false);

  const blocker = useBlocker(({ currentLocation, nextLocation }) => {
    const shouldBlock = dirty && currentLocation.pathname !== nextLocation.pathname;
    if (shouldBlock) {
      // Capture at block time: the wizard's post-save navigation races the settle.
      heldWhileSubmitting.current = isSubmitting;
    }
    return shouldBlock;
  });

  const blocked = blocker.state === 'blocked';

  useEffect(() => {
    if (!blocked) {
      return;
    }
    if (!isSubmitting && heldWhileSubmitting.current) {
      heldWhileSubmitting.current = false;
      blocker.proceed?.();
    }
  }, [blocked, isSubmitting, blocker]);

  if (!blocked) {
    return null;
  }

  if (isSubmitting || heldWhileSubmitting.current) {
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
