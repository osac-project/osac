import { useMemo } from 'react';

import type { Tenant } from '@osac/types/private';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { GLOBAL_TENANT_VALUE } from './catalogItemDisplay';

interface CatalogTenantFilterProps {
  selected: string[];
  tenants: Tenant[];
  isLoading: boolean;
  loadError?: unknown;
  onToggleTenant: (diskImage: string) => void;
  onClearTenants: () => void;
}

const CatalogTenantFilter = ({
  selected,
  tenants,
  isLoading,
  loadError,
  onToggleTenant,
  onClearTenants,
}: CatalogTenantFilterProps) => {
  const { t } = useTranslation();

  const tenantOptions = useMemo(
    () =>
      tenants
        .filter((tenant) => tenant.id !== GLOBAL_TENANT_VALUE)
        .map((tenant) => ({
          value: tenant.id,
          label: tenant.metadata?.name ?? tenant.id,
        }))
        .sort((a, b) => a.label.localeCompare(b.label)),
    [tenants],
  );

  return (
    <MultiSelectFilter
      label={t('Tenant')}
      options={tenantOptions}
      selected={selected}
      onToggle={onToggleTenant}
      onClear={onClearTenants}
      isLoading={isLoading}
      error={loadError}
      errorTitle={t('Unable to load tenants')}
    />
  );
};

export default CatalogTenantFilter;
