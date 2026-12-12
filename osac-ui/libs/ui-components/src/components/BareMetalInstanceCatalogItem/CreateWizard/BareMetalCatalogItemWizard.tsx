import { useCallback, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { WizardStep } from '@patternfly/react-core';

import type { BareMetalInstanceCatalogItem } from '@osac/types';
import { BareMetalInstanceCatalogItems, BareMetalInstanceTemplates } from '@osac/types';

import BareMetalCatalogConfigurationStep from './BareMetalCatalogConfigurationStep';
import BareMetalCatalogReviewStep from './BareMetalCatalogReviewStep';
import {
  buildBareMetalCatalogItemCreatePayload,
  buildBareMetalCatalogItemUpdateRequest,
} from './payload';
import {
  type BareMetalCatalogWizardStepId,
  bareMetalCatalogStepHasErrors,
  buildBareMetalCatalogStepSchema,
} from './validation';
import {
  type BareMetalCatalogItemEditResources,
  type BareMetalCatalogItemValues,
  getBareMetalCatalogItemInitialValues,
} from './values';
import { useCreateResource, useUpdateResource } from '../../../api/use-resource';
import { useSession } from '../../../hooks/use-session';
import { useTranslation } from '../../../hooks/useTranslation';
import CatalogGeneralStep from '../../CatalogItem/CatalogGeneralStep';
import ResourceWizardShell from '../../Resource/ResourceWizardShell';
import { OSACWizardFooter } from '../../Wizard/OSACWizardFooter';

interface BareMetalCatalogItemWizardProps {
  item?: BareMetalInstanceCatalogItem;
  editResources?: BareMetalCatalogItemEditResources;
}

const BareMetalCatalogItemWizard = ({ item, editResources }: BareMetalCatalogItemWizardProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const navigate = useNavigate();
  const [currentStep, setCurrentStep] = useState<BareMetalCatalogWizardStepId>('general');

  const {
    mutateAsync: createAsync,
    error: createErr,
    reset: resetCreate,
  } = useCreateResource(BareMetalInstanceCatalogItems);
  const {
    mutateAsync: updateAsync,
    error: updateErr,
    reset: resetUpdate,
  } = useUpdateResource(BareMetalInstanceCatalogItems);

  const handleErrorReset = useCallback(() => {
    resetCreate();
    resetUpdate();
  }, [resetCreate, resetUpdate]);

  const initialValues = useMemo(
    () => getBareMetalCatalogItemInitialValues(item, editResources),
    [editResources, item],
  );

  const validationSchema = useMemo(
    () => buildBareMetalCatalogStepSchema(currentStep, t, role),
    [currentStep, role, t],
  );

  const onSubmit = async (values: BareMetalCatalogItemValues) => {
    try {
      if (item) {
        await updateAsync(buildBareMetalCatalogItemUpdateRequest(item, values));
        navigate(`/catalog/bare-metal/${item.id}`);
      } else {
        const resp = await createAsync({
          object: buildBareMetalCatalogItemCreatePayload(values),
        });
        navigate(resp.object?.id ? `/catalog/bare-metal/${resp.object.id}` : '/catalog/bare-metal');
      }
    } catch {
      // nothing to do, tanstack handles the error
    }
  };

  return (
    <ResourceWizardShell<BareMetalCatalogItemValues, BareMetalCatalogWizardStepId>
      initialValues={initialValues}
      validationSchema={validationSchema}
      onSubmit={onSubmit}
      parentTo="/catalog"
      parentLabel={t('Catalog')}
      title={item ? t('Edit bare metal catalog item') : t('Create bare metal catalog item')}
      navAriaLabel={t('Create bare metal catalog item steps')}
      onStepChange={setCurrentStep}
      footer={
        <OSACWizardFooter
          onCancel={() => navigate('/catalog')}
          stepHasErrors={bareMetalCatalogStepHasErrors}
          isEdit={!!item}
          error={createErr || updateErr}
          onErrorReset={handleErrorReset}
        />
      }
    >
      <WizardStep id="general" name={t('General')}>
        {currentStep === 'general' && (
          <CatalogGeneralStep
            isEdit={!!item}
            templateService={BareMetalInstanceTemplates}
            templateFieldId="bare-metal-catalog-item-template"
          />
        )}
      </WizardStep>
      <WizardStep id="configuration" name={t('Configuration')}>
        {currentStep === 'configuration' && <BareMetalCatalogConfigurationStep />}
      </WizardStep>
      <WizardStep id="review" name={t('Review')}>
        {currentStep === 'review' && <BareMetalCatalogReviewStep item={item} />}
      </WizardStep>
    </ResourceWizardShell>
  );
};

export default BareMetalCatalogItemWizard;
