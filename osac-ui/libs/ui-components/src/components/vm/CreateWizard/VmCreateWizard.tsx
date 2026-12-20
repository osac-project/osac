import { useCallback, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { PageSection, PageSectionTypes, Wizard, WizardStep } from '@patternfly/react-core';
import { Formik } from 'formik';

import {
  ComputeInstanceCatalogItem,
  ComputeInstanceCatalogItems,
  ComputeInstances,
} from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import { FieldValidationProvider } from '@osac/ui-components/components/Form/FieldValidationContext';
import LeaveFormConfirmation from '@osac/ui-components/components/Form/LeaveFormConfirmation';
import { CatalogStep } from '@osac/ui-components/components/ProvisioningWizard/CatalogStep';
import { OSACWizardFooter } from '@osac/ui-components/components/Wizard/OSACWizardFooter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { ComputeInstanceWizardValues } from './fields';
import { getComputeInstanceInitialValues } from './fields';
import { buildComputeInstanceCreatePayload } from './payload';
import { type VmWizardStepId, buildComputeInstanceStepSchema } from './schemas';
import VmAccessStep from './VmAccessStep';
import { VmConfigurationStep } from './VmConfigurationStep';
import VmGeneralStep from './VmGeneralStep';
import { VmNetworkingStep } from './VmNetworkingStep';
import { VmReviewStep } from './VmReviewStep';
import { VmStorageStep } from './VmStorageStep';
import VmUserData from './VmUserData';

interface Props {
  /** Catalog item snapshot for a catalog-origin launch; omit for list-origin creation. */
  catalogItem?: ComputeInstanceCatalogItem;
  onClosed: () => void;
}

const VmCreateWizard = ({ catalogItem, onClosed }: Props) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const provision = useCreateResource(ComputeInstances);
  const [selectedCatalogItem, setSelectedCatalogItem] = useState(catalogItem);
  const includeCatalogStep = !catalogItem;
  const [activeStep, setActiveStep] = useState<VmWizardStepId>(
    includeCatalogStep ? 'catalog' : 'general',
  );
  const [validationAlert, setValidationAlert] = useState(false);
  const steps: VmWizardStepId[] = [
    ...(includeCatalogStep ? (['catalog'] as const) : []),
    'general',
    'configuration',
    'storage',
    'networking',
    'access',
    'review',
  ];
  const stepLabels: Record<VmWizardStepId, string> = {
    catalog: t('Catalog item'),
    general: t('General'),
    configuration: t('Compute configuration'),
    storage: t('Storage'),
    networking: t('Networking'),
    access: t('Access & Initial run'),
    review: t('Review'),
  };

  const handleSubmit = useCallback(
    async (values: ComputeInstanceWizardValues) => {
      if (!values.catalogItemReference.id || !values.catalogItemReference.name) {
        return;
      }
      try {
        const created = await provision.mutateAsync({
          object: buildComputeInstanceCreatePayload(values, selectedCatalogItem),
        });
        if (created?.object?.id) {
          navigate(`/vms/${created.object.id}`);
        }
      } catch {
        // Surfaced via provision.error in the footer; nothing further to do here.
      }
    },
    [navigate, provision, selectedCatalogItem],
  );

  const initialValues = useMemo(
    () => getComputeInstanceInitialValues(selectedCatalogItem),
    [selectedCatalogItem],
  );
  const schema = useMemo(() => buildComputeInstanceStepSchema(activeStep, t), [activeStep, t]);
  const stepHasErrors = useCallback(
    (_stepId: string, errors: Record<string, unknown>) => {
      return Boolean(schema && Object.keys(errors).length > 0);
    },
    [schema],
  );
  return (
    <Formik<ComputeInstanceWizardValues>
      initialValues={initialValues}
      enableReinitialize
      validationSchema={schema}
      onSubmit={handleSubmit}
    >
      <VmUserData initializeFamily={activeStep !== 'catalog' && activeStep !== 'general'}>
        {({ isSecretCleared, isCheckingSecret, secretError, imageError }) => (
          <FieldValidationProvider showErrors={validationAlert}>
            <LeaveFormConfirmation />
            <PageSection hasBodyWrapper={false} type={PageSectionTypes.wizard}>
              <Wizard
                isVisitRequired
                onStepChange={(_, step) => {
                  setActiveStep(String(step.id) as VmWizardStepId);
                  setValidationAlert(false);
                }}
                footer={
                  <OSACWizardFooter
                    onCancel={onClosed}
                    stepHasErrors={stepHasErrors}
                    error={provision.error}
                    onErrorReset={provision.reset}
                  />
                }
              >
                {steps.map((step) => (
                  <WizardStep key={step} id={step} name={stepLabels[step]}>
                    {includeCatalogStep && step === 'catalog' && (
                      <CatalogStep<ComputeInstanceCatalogItem, ComputeInstanceWizardValues>
                        catalogService={ComputeInstanceCatalogItems}
                        getInitialFormValues={getComputeInstanceInitialValues}
                        onCatalogItemSelected={setSelectedCatalogItem}
                      />
                    )}
                    {step === 'general' && <VmGeneralStep />}
                    {step === 'configuration' && <VmConfigurationStep imageError={imageError} />}
                    {step === 'storage' && <VmStorageStep />}
                    {step === 'networking' && <VmNetworkingStep />}
                    {step === 'access' && (
                      <VmAccessStep
                        isSecretCleared={isSecretCleared}
                        isCheckingSecret={isCheckingSecret}
                        secretError={secretError}
                        imageError={imageError}
                      />
                    )}
                    {step === 'review' && <VmReviewStep isSecretCleared={isSecretCleared} />}
                  </WizardStep>
                ))}
              </Wizard>
            </PageSection>
          </FieldValidationProvider>
        )}
      </VmUserData>
    </Formik>
  );
};

export default VmCreateWizard;
