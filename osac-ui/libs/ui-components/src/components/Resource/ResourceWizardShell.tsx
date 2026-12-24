import type { ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Breadcrumb,
  BreadcrumbItem,
  Button,
  PageSection,
  PageSectionTypes,
  Title,
  Wizard,
} from '@patternfly/react-core';
import type { WizardProps } from '@patternfly/react-core';
import { Formik, type FormikValues } from 'formik';
import type { AnyObjectSchema } from 'yup';

import { FieldValidationProvider } from '../Form/FieldValidationContext';
import LeaveFormConfirmation from '../Form/LeaveFormConfirmation';

interface ResourceWizardShellProps<TValues extends FormikValues, TStepId extends string> {
  initialValues: TValues;
  validationSchema: AnyObjectSchema | undefined;
  onSubmit: (values: TValues) => Promise<void>;
  parentTo: string;
  parentLabel: string;
  title: string;
  navAriaLabel: string;
  startIndex?: number;
  onStepChange: (stepId: TStepId) => void;
  footer: NonNullable<WizardProps['footer']>;
  /** Keep route exit blocked while the form is submitting, so a slow save cannot be abandoned. */
  blockWhileSubmitting?: boolean;
  children: ReactNode;
}

const ResourceWizardShell = <TValues extends FormikValues, TStepId extends string>({
  initialValues,
  validationSchema,
  onSubmit,
  parentTo,
  parentLabel,
  title,
  navAriaLabel,
  startIndex,
  onStepChange,
  footer,
  blockWhileSubmitting,
  children,
}: ResourceWizardShellProps<TValues, TStepId>) => {
  const navigate = useNavigate();

  return (
    <Formik<TValues>
      initialValues={initialValues}
      validationSchema={validationSchema}
      onSubmit={onSubmit}
    >
      <>
        <PageSection hasBodyWrapper={false}>
          <Breadcrumb>
            <BreadcrumbItem>
              <Button variant="link" isInline onClick={() => navigate(parentTo)}>
                {parentLabel}
              </Button>
            </BreadcrumbItem>
            <BreadcrumbItem isActive>{title}</BreadcrumbItem>
          </Breadcrumb>
          <Title headingLevel="h1" size="3xl">
            {title}
          </Title>
        </PageSection>
        <FieldValidationProvider>
          <LeaveFormConfirmation blockWhileSubmitting={blockWhileSubmitting} />
          <PageSection hasBodyWrapper={false} type={PageSectionTypes.wizard} aria-label={title}>
            <Wizard
              navAriaLabel={navAriaLabel}
              isVisitRequired
              startIndex={startIndex}
              footer={footer}
              onStepChange={(_, step) => onStepChange(step.id as TStepId)}
            >
              {children}
            </Wizard>
          </PageSection>
        </FieldValidationProvider>
      </>
    </Formik>
  );
};

export default ResourceWizardShell;
