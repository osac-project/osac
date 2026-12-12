import { Stack, StackItem } from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { showsFreeTextBillingId } from './tenantBilling';
import TenantBillingStatus from './TenantBillingStatus';
import TenantExternalBillingId from './TenantExternalBillingId';
import type { TenantBilling } from './useTenantBilling';

interface TenantBillingFieldProps {
  tenant: Tenant;
  billing: TenantBilling;
}

const TenantBillingField = ({ tenant, billing }: TenantBillingFieldProps) => {
  if (!billing.configured) {
    return <TenantExternalBillingId tenant={tenant} />;
  }
  const status = <TenantBillingStatus tenant={tenant} billing={billing} />;
  if (!showsFreeTextBillingId(tenant.id, billing)) {
    return status;
  }

  return (
    <Stack>
      <StackItem>{status}</StackItem>
      <StackItem>
        <TenantExternalBillingId tenant={tenant} />
      </StackItem>
    </Stack>
  );
};

export default TenantBillingField;
