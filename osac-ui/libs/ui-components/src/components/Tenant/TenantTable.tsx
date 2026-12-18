import { useMemo } from 'react';
import { Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { Tenant } from '@osac/types/private';

import { tenantDetailsPath } from './routes';
import TenantActionsMenu from './TenantActionsMenu';
import { showsTenantBillingSetupLink, tenantBillingFieldLabel } from './tenantBilling';
import TenantBillingField from './TenantBillingField';
import TenantBillingSetupLink from './TenantBillingSetupLink';
import TenantStatusLabel from './TenantStatusLabel';
import type { TenantBilling } from './useTenantBilling';
import { useTranslation } from '../../hooks/useTranslation';
import { Timestamp } from '../Primitives/Timestamp';
import ResourceNameField from '../Resource/ResourceNameField';

interface TenantTableProps {
  tenants: Tenant[];
  billing: TenantBilling;
}

const TenantTable = ({ tenants, billing }: TenantTableProps) => {
  const { t } = useTranslation();

  const columnLabels = useMemo(
    () => ({
      tenant: t('Tenant'),
      status: t('Status'),
      primaryDomain: t('Primary domain'),
      externalBillingId: tenantBillingFieldLabel(billing.configured, t),
      registered: t('Registered'),
      actions: t('Actions'),
    }),
    [t, billing.configured],
  );

  return (
    <Table aria-label={t('Tenants')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columnLabels.tenant}</Th>
          <Th>{columnLabels.status}</Th>
          <Th>{columnLabels.primaryDomain}</Th>
          <Th>{columnLabels.externalBillingId}</Th>
          <Th>{columnLabels.registered}</Th>
          <Th aria-label={columnLabels.actions} />
        </Tr>
      </Thead>
      <Tbody>
        {tenants.map((tenant) => (
          <Tr key={tenant.id}>
            <Td dataLabel={columnLabels.tenant}>
              <ResourceNameField
                resource={tenant}
                title={tenant.metadata?.name ?? tenant.id}
                detailsUrl={tenantDetailsPath(tenant.id)}
              />
            </Td>
            <Td dataLabel={columnLabels.status}>
              <Stack>
                <StackItem>
                  <TenantStatusLabel
                    tenantId={tenant.id}
                    state={tenant.status?.state}
                    billing={billing}
                    deleting={Boolean(tenant.metadata?.deletionTimestamp)}
                  />
                </StackItem>
                {showsTenantBillingSetupLink(tenant.id, billing) ? (
                  <StackItem>
                    <TenantBillingSetupLink tenant={tenant} />
                  </StackItem>
                ) : null}
              </Stack>
            </Td>
            <Td dataLabel={columnLabels.primaryDomain}>{tenant.spec?.domains?.[0] ?? '—'}</Td>
            <Td dataLabel={columnLabels.externalBillingId}>
              <TenantBillingField tenant={tenant} billing={billing} />
            </Td>
            <Td dataLabel={columnLabels.registered}>
              <Timestamp value={tenant.metadata?.creationTimestamp} />
            </Td>
            <Td dataLabel={columnLabels.actions} isActionCell>
              <TenantActionsMenu tenant={tenant} />
            </Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  );
};

export default TenantTable;
