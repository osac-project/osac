import { useCallback, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { PageSection, PageSectionTypes, Wizard, WizardStep } from '@patternfly/react-core';
import { Formik } from 'formik';

import { ClusterCatalogItem, ClusterCatalogItems, Clusters } from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import { FieldValidationProvider } from '@osac/ui-components/components/Form/FieldValidationContext';
import LeaveFormConfirmation from '@osac/ui-components/components/Form/LeaveFormConfirmation';
import { CatalogStep } from '@osac/ui-components/components/ProvisioningWizard/CatalogStep';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ClusterAddOnOperatorsStep from './ClusterAddOnOperatorsStep';
import ClusterConfigurationStep from './ClusterConfigurationStep';
import ClusterGeneralStep from './ClusterGeneralStep';
import { ClusterNetworkingStep } from './ClusterNetworkingStep';
import { ClusterReviewStep } from './ClusterReviewStep';
import { type ClusterWizardValues, getInitialFormValues } from './fields';
import { operatorFieldViolation } from './operatorFieldViolation';
import { buildClusterCreatePayload } from './payload';
import { type ClusterWizardStepId, buildClusterStepSchema } from './schemas';

interface Props {
  /** Catalog item snapshot for a catalog-origin launch; omit for list-origin creation. */
  catalogItem?: ClusterCatalogItem;
  onClosed: () => void;
}

const ClusterCreateWizard = ({ catalogItem, onClosed }: Props) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const provision = useCreateResource(Clusters);
  const [selectedCatalogItem, setSelectedCatalogItem] = useState(catalogItem);
  const includeCatalogStep = !catalogItem;
  const [activeStep, setActiveStep] = useState<ClusterWizardStepId>(
    includeCatalogStep ? 'catalog' : 'general',
  );
  const [validationAlert, setValidationAlert] = useState(false);
  const [operatorError, setOperatorError] = useState<string>();
  const [submissionError, setSubmissionError] = useState<Error>();
  const { reset } = provision;
  const resetSubmitError = useCallback(() => {
    reset();
    setSubmissionError(undefined);
  }, [reset]);
  const steps: ClusterWizardStepId[] = [
    ...(includeCatalogStep ? (['catalog'] as const) : []),
    'general',
    'configuration',
    'networking',
    'addOnOperators',
    'review',
  ];
  const stepLabels: Record<ClusterWizardStepId, string> = {
    catalog: t('Catalog item'),
    general: t('General'),
    configuration: t('Configuration'),
    networking: t('Networking'),
    addOnOperators: t('Add-on operators'),
    review: t('Review'),
  };

  const handleSubmit = useCallback(
    async (values: ClusterWizardValues) => {
      setSubmissionError(undefined);
      const policy = selectedCatalogItem?.fields?.addOnOperators?.behavior;
      if (
        policy?.case === 'editable' &&
        (policy.value.defaultValue?.items.length ?? 0) > 0 &&
        values.spec.addOnOperators.value.length === 0
      ) {
        const message = t(
          'This empty operator selection cannot be applied yet. Restore an operator to create this cluster.',
        );
        setOperatorError(message);
        setSubmissionError(new Error(message));
        return;
      }
      try {
        const created = await provision.mutateAsync({ object: buildClusterCreatePayload(values) });
        if (created.object?.id) {
          navigate(`/clusters/${created.object.id}`);
        }
      } catch (error) {
        setOperatorError(operatorFieldViolation(error));
      }
    },
    [navigate, provision, selectedCatalogItem, t],
  );

  const initialValues = useMemo(
    () => getInitialFormValues(selectedCatalogItem),
    [selectedCatalogItem],
  );

  const schema = useMemo(() => buildClusterStepSchema(activeStep, t), [activeStep, t]);
  const stepHasErrors = useCallback(
    (_stepId: string, errors: Record<string, unknown>) => {
      return Boolean(schema && Object.keys(errors).length > 0);
    },
    [schema],
  );
  return (
    <Formik<ClusterWizardValues>
      initialValues={initialValues}
      enableReinitialize
      validationSchema={schema}
      onSubmit={handleSubmit}
    >
      <FieldValidationProvider showErrors={validationAlert}>
        <LeaveFormConfirmation />
        <PageSection hasBodyWrapper={false} type={PageSectionTypes.wizard}>
          <Wizard
            isVisitRequired
            onStepChange={(_, step) => {
              setActiveStep(String(step.id) as ClusterWizardStepId);
              setValidationAlert(false);
            }}
            footer={
              <OSACWizardFooter
                onCancel={onClosed}
                stepHasErrors={stepHasErrors}
                error={submissionError ?? provision.error}
                onErrorReset={resetSubmitError}
              />
            }
          >
            {steps.map((step) => (
              <WizardStep key={step} id={step} name={stepLabels[step]}>
                {includeCatalogStep && step === 'catalog' && (
                  <CatalogStep<ClusterCatalogItem, ClusterWizardValues>
                    catalogService={ClusterCatalogItems}
                    getInitialFormValues={getInitialFormValues}
                    onCatalogItemSelected={(item) => {
                      setSelectedCatalogItem(item);
                      setOperatorError(undefined);
                    }}
                  />
                )}
                {step === 'general' && <ClusterGeneralStep />}
                {step === 'configuration' && <ClusterConfigurationStep />}
                {step === 'networking' && <ClusterNetworkingStep />}
                {step === 'addOnOperators' && (
                  <ClusterAddOnOperatorsStep
                    serverError={operatorError}
                    onSelectionChange={() => setOperatorError(undefined)}
                  />
                )}
                {step === 'review' && <ClusterReviewStep />}
              </WizardStep>
            ))}
          </Wizard>
        </PageSection>
      </FieldValidationProvider>
    </Formik>
  );
};

export default ClusterCreateWizard;
