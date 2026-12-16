import { useCallback, useEffect, useRef, useState } from 'react';
import {
  ActionList,
  ActionListGroup,
  ActionListItem,
  Alert,
  Button,
  Stack,
  StackItem,
  WizardFooterWrapper,
  useWizardContext,
} from '@patternfly/react-core';
import type { FormikErrors } from 'formik';
import { useFormikContext } from 'formik';

import { getErrorMessage } from '@osac/ui-components/utils/error';

import { useTranslation } from '../../hooks/useTranslation';
import { useFieldValidation } from '../Form/FieldValidationContext';

interface OSACWizardFooterProps {
  onCancel: () => void;
  stepHasErrors: (stepId: string, errors: FormikErrors<unknown>) => boolean;
  isEdit?: boolean;
  error: unknown;
  onErrorReset?: () => void;
  isNextDisabled?: boolean;
  /** Disables the submit button on the last step while the form has no changes. */
  disableSubmitWhenPristine?: boolean;
  submitLabel?: string;
  errorTitle?: string;
}

export const OSACWizardFooter = ({
  onCancel,
  stepHasErrors,
  isEdit,
  error,
  onErrorReset,
  isNextDisabled = false,
  disableSubmitWhenPristine = false,
  submitLabel,
  errorTitle,
}: OSACWizardFooterProps) => {
  const { t } = useTranslation();
  const { activeStep, goToStepByIndex, mainWrapperRef, setStep, steps } = useWizardContext();
  const { submitForm, validateForm, isSubmitting, dirty } = useFormikContext();
  const { setShowErrors } = useFieldValidation();
  const [validationAlert, setValidationAlert] = useState(false);
  const keepValidationFeedbackRef = useRef(false);

  const stepIndex = activeStep?.index ?? 1;
  const isFirst = stepIndex <= 1;
  const isLast = stepIndex >= steps.length;

  useEffect(() => {
    if (!keepValidationFeedbackRef.current) {
      setValidationAlert(false);
      setShowErrors(false);
    }
    keepValidationFeedbackRef.current = false;
    onErrorReset?.();
  }, [activeStep.id, onErrorReset, setShowErrors]);

  const handleBack = useCallback(() => {
    if (isFirst || isSubmitting) {
      return;
    }
    goToStepByIndex(stepIndex - 1);
  }, [goToStepByIndex, isFirst, isSubmitting, stepIndex]);

  const handleNextOrCreate = useCallback(async () => {
    if (isSubmitting) {
      return;
    }
    if (isLast) {
      const errors = await validateForm();
      if (Object.keys(errors).length > 0) {
        const invalidStep = steps.find(
          (step) => step.index !== activeStep.index && stepHasErrors(String(step.id), errors),
        );
        setValidationAlert(true);
        setShowErrors(true);
        if (invalidStep) {
          keepValidationFeedbackRef.current = true;
          setStep({ id: invalidStep.id, status: 'error' });
          goToStepByIndex(invalidStep.index);
          // goToStepByIndex, unlike goToNextStep/goToPrevStep, does not move focus.
          // Land on the first invalid control so the user starts at the error.
          setTimeout(() => {
            const main = mainWrapperRef.current;
            const firstInvalid = main?.querySelector<HTMLElement>('[aria-invalid="true"]');
            (firstInvalid ?? main)?.focus();
          }, 0);
        }
        return;
      }
      steps.forEach((step) => setStep({ id: step.id, status: 'default' }));
      await submitForm();
      return;
    }
    const errors = await validateForm();

    if (stepHasErrors(String(activeStep.id), errors)) {
      setValidationAlert(true);
      setShowErrors(true);
      return;
    }
    setValidationAlert(false);
    setShowErrors(false);
    setStep({ id: activeStep.id, status: 'default' });
    goToStepByIndex(stepIndex + 1);
  }, [
    activeStep.id,
    activeStep.index,
    isSubmitting,
    submitForm,
    validateForm,
    goToStepByIndex,
    isLast,
    mainWrapperRef,
    setShowErrors,
    setStep,
    stepHasErrors,
    stepIndex,
    steps,
  ]);

  const submitButtonLabel = submitLabel ?? (isEdit ? t('Edit') : t('Create'));

  return (
    <WizardFooterWrapper>
      <Stack hasGutter>
        {validationAlert && (
          <StackItem>
            <Alert
              variant="danger"
              isInline
              title={t('Fix the highlighted errors before continuing.')}
            />
          </StackItem>
        )}
        {!!error && isLast && (
          <StackItem>
            <Alert
              variant="danger"
              isInline
              title={
                errorTitle ??
                (isEdit ? t('Failed to edit resource') : t('Failed to create resource'))
              }
            >
              {getErrorMessage(error)}
            </Alert>
          </StackItem>
        )}
        <StackItem>
          <ActionList>
            <ActionListGroup>
              <ActionListItem>
                <Button
                  variant="secondary"
                  onClick={handleBack}
                  isDisabled={isFirst || isSubmitting}
                  isAriaDisabled={isFirst || isSubmitting}
                >
                  {t('Back')}
                </Button>
              </ActionListItem>
              <ActionListItem>
                <Button
                  type="button"
                  variant="primary"
                  onClick={() => void handleNextOrCreate()}
                  isDisabled={
                    isSubmitting ||
                    isNextDisabled ||
                    (isLast && disableSubmitWhenPristine && !dirty)
                  }
                  isLoading={isSubmitting}
                >
                  {isLast ? submitButtonLabel : t('Next')}
                </Button>
              </ActionListItem>
              <ActionListItem>
                <Button variant="link" onClick={onCancel} isDisabled={isSubmitting}>
                  {t('Cancel')}
                </Button>
              </ActionListItem>
            </ActionListGroup>
          </ActionList>
        </StackItem>
      </Stack>
    </WizardFooterWrapper>
  );
};
