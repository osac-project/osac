import { useMemo } from 'react';

import { Tenants } from '@osac/types/private';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { GLOBAL_TENANT_VALUE } from './catalogItemDisplay';

interface CatalogTenantFilterProps {
  selected: string[];
  onToggleTenant: (diskImage: string) => void;
  onClearTenants: () => void;
}

const CatalogTenantFilter = ({
  selected,
  onToggleTenant,
  onClearTenants,
}: CatalogTenantFilterProps) => {
  const { t } = useTranslation();

  const {
    data: tenantsResponse,
    isLoading: tenantsLoading,
    error: tenantsError,
  } = useListAllResources(Tenants);

  const tenantOptions = useMemo(
    () =>
      tenantsResponse?.items
        .filter((tenant) => tenant.id !== GLOBAL_TENANT_VALUE)
        .map((tenant) => ({
          value: tenant.id,
          label: tenant.metadata?.name ?? tenant.id,
        }))
        .sort((a, b) => a.label.localeCompare(b.label)) ?? [],
    [tenantsResponse],
  );

  return (
    <MultiSelectFilter
      label={t('Tenant')}
      options={tenantOptions}
      selected={selected}
      onToggle={onToggleTenant}
      onClear={onClearTenants}
      isLoading={tenantsLoading}
      error={tenantsError}
      errorTitle={t('Unable to load tenants')}
    />
  );
};

export default CatalogTenantFilter;
