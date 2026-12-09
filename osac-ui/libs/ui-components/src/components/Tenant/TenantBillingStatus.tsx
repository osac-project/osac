import { Icon } from '@patternfly/react-core';
import ExclamationTriangleIcon from '@patternfly/react-icons/dist/esm/icons/exclamation-triangle-icon';

import type { Tenant } from '@osac/types/private';

import { tenantBillingState, tenantBillingStateLabel } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';
import { mapBillingConnectError } from '../Billing/billing-errors';
import { useTranslation } from '../../hooks/useTranslation';
import { billingLoadErrorExplanation } from '../Billing/Assignments/billingAssignmentErrors';

interface TenantBillingStatusProps {
  tenant: Tenant;
  billing: TenantBilling;
}

const TenantBillingStatus = ({ tenant, billing }: TenantBillingStatusProps) => {
  const { t } = useTranslation();

  if (billing.listError) {
    return <>{billingLoadErrorExplanation(mapBillingConnectError(billing.listError), t)}</>;
  }
  if (billing.isLoading) {
    return <>{t('Checking billing status…')}</>;
  }
  const state = tenantBillingState(tenant.id, billing, t);
  const label = tenantBillingStateLabel(state, billing.providerName, t);
  if (state.kind === 'connected') {
    return <>{label}</>;
  }
  return (
    <>
      <Icon status="warning" size="sm">
        <ExclamationTriangleIcon />
      </Icon>{' '}
      {label}
    </>
  );
};

export default TenantBillingStatus;
