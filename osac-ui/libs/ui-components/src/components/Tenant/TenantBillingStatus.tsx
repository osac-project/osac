import type { Tenant } from '@osac/types/private';

import {
  tenantBillingState,
  tenantBillingStateLabel,
  tenantBillingStatusKind,
} from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { ResourceStatusLabel } from '../Resource/ResourceStatusLabel';

interface TenantBillingStatusProps {
  tenant: Tenant;
  billing: TenantBilling;
}

const TenantBillingStatus = ({ tenant, billing }: TenantBillingStatusProps) => {
  const { t } = useTranslation();

  if (billing.listError) {
    return <>{getErrorMessage(billing.listError)}</>;
  }
  if (billing.isLoading) {
    return <>{t('Checking billing status…')}</>;
  }
  const state = tenantBillingState(tenant.id, billing, t);
  const label = tenantBillingStateLabel(state, billing.providerName, t);
  return <ResourceStatusLabel status={tenantBillingStatusKind(state.kind)} text={label} />;
};

export default TenantBillingStatus;
