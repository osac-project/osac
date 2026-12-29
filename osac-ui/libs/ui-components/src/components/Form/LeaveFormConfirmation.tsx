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

/**
 * Placed inside a <Formik> tree, blocks React Router navigation when the form
 * is dirty, and shows a confirmation modal letting the user either discard
 * changes and proceed or stay on the page. The block also holds while a
 * submit is in flight — a save cannot be abandoned mid-flight — so
 * mid-submit the modal asks the user to wait for the save to finish instead.
 * A held exit resumes on its own once the submit settles, which is also what
 * lets a wizard navigate to its own success page right after the save; a
 * form that unmounts instead (a wizard rendering its own success screen)
 * cancels the held exit through the blocker's cleanup.
 */
const LeaveFormConfirmation = () => {
  const { t } = useTranslation();
  const { dirty, isSubmitting } = useFormikContext();
  /** True while a blocked exit is waiting for the submit to settle. */
  const heldWhileSubmitting = useRef(false);

  const blocker = useBlocker(({ currentLocation, nextLocation }) => {
    const shouldBlock = dirty && currentLocation.pathname !== nextLocation.pathname;
    if (shouldBlock) {
      // Each blocked exit records whether it must wait for the submit: the
      // capture happens here because a wizard's own post-save navigation and
      // the submit's settle share one microtask chain, so no committed
      // render may ever show the block while still submitting. A fresh
      // non-submitting block overwrites any hold a cancelled exit left.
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
      // The submit settled: the held exit resumes now that nothing is in
      // flight. A hold the user cancelled (Keep editing) was overwritten by
      // the next block, and a plain dirty exit never held in the first
      // place, so only exits still waiting for the submit reach this point.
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
