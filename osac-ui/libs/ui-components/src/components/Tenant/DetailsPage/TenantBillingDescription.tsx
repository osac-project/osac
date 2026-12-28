import { Link } from 'react-router-dom';
import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { BillingProviderState, type Tenant } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import { Timestamp } from '../../Primitives/Timestamp';
import { tenantBillingStepPath } from '../routes';
import { currentTenantAssignment } from '../tenantBilling';
import TenantBillingStatus from '../TenantBillingStatus';
import type { TenantBilling } from '../useTenantBilling';

interface TenantBillingDescriptionProps {
  tenant: Tenant;
  billing: TenantBilling;
}

const TenantBillingDescription = ({ tenant, billing }: TenantBillingDescriptionProps) => {
  const { t } = useTranslation();
  const assignment = currentTenantAssignment(tenant.id, billing.assignments);
  const billingIsNotConfigured =
    billing.providerStatusAllowed &&
    !billing.providerStatusIsLoading &&
    !billing.providerStatusError &&
    billing.providerState === BillingProviderState.NOT_CONFIGURED;
  const canCompleteBillingSetup =
    billingIsNotConfigured ||
    (billing.configured && !assignment && !billing.isLoading && !billing.listError);
  const status = billing.providerStatusIsLoading ? (
    t('Checking billing status…')
  ) : !billing.providerStatusAllowed || billing.providerStatusError ? (
    t('Billing status unavailable')
  ) : billingIsNotConfigured ? (
    t('Not configured')
  ) : (
    <TenantBillingStatus tenant={tenant} billing={billing} />
  );

  return (
    <DescriptionListGroup>
      <DescriptionListTerm>{t('Billing')}</DescriptionListTerm>
      <DescriptionListDescription>
        <Stack hasGutter>
          <StackItem>
            {status}
            {canCompleteBillingSetup ? (
              <>
                {' · '}
                <Link to={tenantBillingStepPath(tenant.id)}>{t('Complete billing setup')}</Link>
              </>
            ) : null}
          </StackItem>
          {assignment && (
            <StackItem>
              <DescriptionList isCompact>
                <DescriptionListGroup>
                  <DescriptionListTerm>{t('Effective interval')}</DescriptionListTerm>
                  <DescriptionListDescription>
                    <Timestamp value={assignment.status?.effectiveFromTimestamp} /> – {t('Current')}
                  </DescriptionListDescription>
                </DescriptionListGroup>
              </DescriptionList>
            </StackItem>
          )}
        </Stack>
      </DescriptionListDescription>
    </DescriptionListGroup>
  );
};

export default TenantBillingDescription;
