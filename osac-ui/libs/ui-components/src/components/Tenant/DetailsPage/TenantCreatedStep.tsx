import { ProgressStepVariant } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import { Timestamp } from '../../Primitives/Timestamp';
import ResourceProgressStep from '../../Resource/ResourceProgressStep';
import type { TenantSetupStep } from '../tenantSetupSteps';

interface TenantCreatedStepProps {
  step: Extract<TenantSetupStep, { type: 'tenant-created' }>;
}

const TenantCreatedStep = ({ step }: TenantCreatedStepProps) => {
  const { t } = useTranslation();
  const title = t('Tenant created');

  return (
    <ResourceProgressStep
      stepId="tenant-created"
      title={title}
      stepStatus={{
        description: <Timestamp value={step.timestamp} />,
        variant: ProgressStepVariant.success,
      }}
    />
  );
};

export default TenantCreatedStep;
