import { Stack, StackItem } from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { showsFreeTextBillingId } from './tenantBilling';
import TenantBillingStatus from './TenantBillingStatus';
import TenantExternalBillingId from './TenantExternalBillingId';
import type { TenantBilling } from './useTenantBilling';

interface TenantBillingFieldProps {
  tenant: Tenant;
  billing: TenantBilling;
  externalBillingIdDisplay?: 'all' | 'value';
}

const TenantBillingField = ({
  tenant,
  billing,
  externalBillingIdDisplay = 'all',
}: TenantBillingFieldProps) => {
  if (!billing.configured) {
    return <TenantExternalBillingId tenant={tenant} display={externalBillingIdDisplay} />;
  }
  const status = <TenantBillingStatus tenant={tenant} billing={billing} />;
  if (!showsFreeTextBillingId(tenant.id, billing)) {
    return status;
  }

  return (
    <Stack>
      <StackItem>{status}</StackItem>
      <StackItem>
        <TenantExternalBillingId tenant={tenant} display={externalBillingIdDisplay} />
      </StackItem>
    </Stack>
  );
};

export default TenantBillingField;
