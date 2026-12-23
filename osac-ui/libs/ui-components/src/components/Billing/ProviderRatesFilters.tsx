import { ToolbarContent, ToolbarGroup } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';
import ListPageToolbar from '../Page/ListPageToolbar';
import SingleSelectFilter from '../Primitives/SingleSelectFilter';

export interface ProviderRateTenant {
  id: string;
  name: string;
}

interface ProviderRatesFiltersProps {
  service: string;
  onServiceChange: (service: string) => void;
  services: string[];
  currencyCode: string;
  onCurrencyCodeChange: (currencyCode: string) => void;
  currencies: string[];
  tenantId?: string;
  onTenantChange: (tenantId?: string) => void;
  tenants: ProviderRateTenant[];
  isRatesLoading: boolean;
  isTenantsLoading: boolean;
}

const ProviderRatesFilters = ({
  service,
  onServiceChange,
  services,
  currencyCode,
  onCurrencyCodeChange,
  currencies,
  tenantId,
  onTenantChange,
  tenants,
  isRatesLoading,
  isTenantsLoading,
}: ProviderRatesFiltersProps) => {
  const { t } = useTranslation();

  return (
    <ListPageToolbar
      clearAllFilters={() => {
        onServiceChange('');
        onCurrencyCodeChange('');
        onTenantChange(undefined);
      }}
    >
      <ToolbarContent>
        <ToolbarGroup>
          <SingleSelectFilter
            label={t('Service')}
            options={services.map((name) => ({ value: name, label: name }))}
            selected={service || undefined}
            onSelect={onServiceChange}
            onClear={() => onServiceChange('')}
            isLoading={isRatesLoading}
          />
          <SingleSelectFilter
            label={t('Currency')}
            options={currencies.map((currency) => ({ value: currency, label: currency }))}
            selected={currencyCode || undefined}
            onSelect={onCurrencyCodeChange}
            onClear={() => onCurrencyCodeChange('')}
            isLoading={isRatesLoading}
          />
          <SingleSelectFilter
            label={t('Tenant filter')}
            options={tenants.map((tenant) => ({ value: tenant.id, label: tenant.name }))}
            selected={tenantId}
            onSelect={onTenantChange}
            onClear={() => onTenantChange(undefined)}
            isLoading={isTenantsLoading}
          />
        </ToolbarGroup>
      </ToolbarContent>
    </ListPageToolbar>
  );
};

export default ProviderRatesFilters;
