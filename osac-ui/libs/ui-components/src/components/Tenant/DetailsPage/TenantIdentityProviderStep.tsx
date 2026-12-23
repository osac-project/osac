import { ProgressStepVariant } from '@patternfly/react-core';

import { TenantState } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import ResourceProgressStep from '../../Resource/ResourceProgressStep';
import type { TenantSetupStep } from '../tenantSetupSteps';
import { tenantSyncStateLabelText } from '../TenantStatusLabel';

interface TenantIdentityProviderStepProps {
  step: Extract<TenantSetupStep, { type: 'identity-provider' }>;
}

const TenantIdentityProviderStep = ({ step }: TenantIdentityProviderStepProps) => {
  const { t } = useTranslation();
  const title = t('Identity provider');
  const variant =
    step.state === TenantState.FAILED
      ? ProgressStepVariant.danger
      : step.state === TenantState.SYNCED
        ? ProgressStepVariant.success
        : ProgressStepVariant.pending;
  const description = [tenantSyncStateLabelText(step.state, t), step.tenantName]
    .filter(Boolean)
    .join(' · ');

  return (
    <ResourceProgressStep
      stepId="identity-provider"
      title={title}
      stepStatus={{ description, isCurrent: variant === ProgressStepVariant.pending, variant }}
    />
  );
};

export default TenantIdentityProviderStep;
