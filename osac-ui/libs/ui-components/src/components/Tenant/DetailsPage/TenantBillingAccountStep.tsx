import { Link } from 'react-router-dom';
import { ProgressStepVariant } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import ResourceProgressStep from '../../Resource/ResourceProgressStep';
import { tenantBillingStepPath } from '../routes';
import { tenantBillingStateLabel } from '../tenantBilling';
import type { TenantSetupStep } from '../tenantSetupSteps';

interface TenantBillingAccountStepProps {
  tenantId: string;
  step: Extract<TenantSetupStep, { type: 'billing-account' }>;
}

const TenantBillingAccountStep = ({ tenantId, step }: TenantBillingAccountStepProps) => {
  const { t } = useTranslation();
  const title = t('Billing account');
  const { state } = step;
  const variant =
    state.kind === 'connected'
      ? ProgressStepVariant.success
      : state.kind === 'failed'
        ? ProgressStepVariant.danger
        : ProgressStepVariant.pending;
  const description =
    state.kind === 'loading'
      ? t('Checking billing status…')
      : state.kind === 'error'
        ? t('Billing status unavailable')
        : tenantBillingStateLabel(state, t);

  return (
    <ResourceProgressStep
      stepId="billing-account"
      title={title}
      titleContent={<Link to={tenantBillingStepPath(tenantId)}>{title}</Link>}
      stepStatus={{ description, isCurrent: variant === ProgressStepVariant.pending, variant }}
    />
  );
};

export default TenantBillingAccountStep;
