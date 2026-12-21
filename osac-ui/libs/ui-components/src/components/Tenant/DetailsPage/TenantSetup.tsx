import { ProgressStepper, Stack, StackItem, Title } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import BillingProviderUnavailableAlert from '../../Billing/BillingProviderUnavailableAlert';
import type { getTenantSetupSteps } from '../tenantSetupSteps';
import type { TenantBilling } from '../useTenantBilling';
import TenantBillingAccountStep from './TenantBillingAccountStep';
import TenantBillingRemediation from './TenantBillingRemediation';
import TenantCreatedStep from './TenantCreatedStep';
import TenantIdentityProviderStep from './TenantIdentityProviderStep';

interface TenantSetupProps {
  tenantId: string;
  steps: ReturnType<typeof getTenantSetupSteps>;
  billing: TenantBilling;
}

const TenantSetup = ({ tenantId, steps, billing }: TenantSetupProps) => {
  const { t } = useTranslation();
  const renderedSteps = steps.map((step) => {
    switch (step.type) {
      case 'tenant-created':
        return <TenantCreatedStep key={step.type} step={step} />;
      case 'billing-account':
        return (
          <TenantBillingAccountStep
            key={step.type}
            tenantId={tenantId}
            step={step}
            providerName={billing.providerName}
          />
        );
      case 'identity-provider':
        return <TenantIdentityProviderStep key={step.type} step={step} />;
    }
  });

  return (
    <section aria-labelledby="tenant-setup-title">
      <Stack hasGutter>
        <StackItem>
          <Title headingLevel="h2" id="tenant-setup-title">
            {t('Tenant setup')}
          </Title>
        </StackItem>
        {billing.isProviderUnavailable && (
          <StackItem>
            <BillingProviderUnavailableAlert />
          </StackItem>
        )}
        <StackItem>
          <ProgressStepper isVertical aria-label={t('Tenant setup steps')}>
            {renderedSteps}
          </ProgressStepper>
        </StackItem>
        <TenantBillingRemediation key={tenantId} tenantId={tenantId} billing={billing} />
      </Stack>
    </section>
  );
};

export default TenantSetup;
