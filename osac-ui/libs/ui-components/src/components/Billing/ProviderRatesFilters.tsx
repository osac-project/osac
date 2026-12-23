import { useState } from 'react';
import {
  FormGroup,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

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
}: ProviderRatesFiltersProps) => {
  const { t } = useTranslation();
  const [isServiceOpen, setIsServiceOpen] = useState(false);
  const [isCurrencyOpen, setIsCurrencyOpen] = useState(false);
  const [isTenantOpen, setIsTenantOpen] = useState(false);
  const selectedTenant = tenants.find((tenant) => tenant.id === tenantId);

  return (
    <Stack hasGutter>
      <StackItem>
        <FormGroup label={t('Service')} fieldId="provider-rate-service">
          <Select
            id="provider-rate-service-select"
            isOpen={isServiceOpen}
            selected={service}
            onSelect={(_event, value) => {
              if (typeof value === 'string') {
                onServiceChange(value);
              }
              setIsServiceOpen(false);
            }}
            onOpenChange={setIsServiceOpen}
            toggle={(toggleRef) => (
              <MenuToggle
                ref={toggleRef}
                id="provider-rate-service"
                onClick={() => setIsServiceOpen((open) => !open)}
                isExpanded={isServiceOpen}
                aria-label={t('Service')}
              >
                {service || t('All')}
              </MenuToggle>
            )}
            shouldFocusToggleOnSelect
            maxMenuHeight="300px"
            aria-label={t('Service')}
          >
            <SelectList>
              <SelectOption value="" isSelected={!service}>
                {t('All')}
              </SelectOption>
              {services.map((name) => (
                <SelectOption key={name} value={name} isSelected={name === service}>
                  {name}
                </SelectOption>
              ))}
            </SelectList>
          </Select>
        </FormGroup>
      </StackItem>
      <StackItem>
        <FormGroup label={t('Currency')} fieldId="provider-rate-currency">
          <Select
            id="provider-rate-currency-select"
            isOpen={isCurrencyOpen}
            selected={currencyCode}
            onSelect={(_event, value) => {
              if (typeof value === 'string') {
                onCurrencyCodeChange(value);
              }
              setIsCurrencyOpen(false);
            }}
            onOpenChange={setIsCurrencyOpen}
            toggle={(toggleRef) => (
              <MenuToggle
                ref={toggleRef}
                id="provider-rate-currency"
                onClick={() => setIsCurrencyOpen((open) => !open)}
                isExpanded={isCurrencyOpen}
                aria-label={t('Currency')}
              >
                {currencyCode || t('All')}
              </MenuToggle>
            )}
            shouldFocusToggleOnSelect
            maxMenuHeight="300px"
            aria-label={t('Currency')}
          >
            <SelectList>
              <SelectOption value="" isSelected={!currencyCode}>
                {t('All')}
              </SelectOption>
              {currencies.map((currency) => (
                <SelectOption
                  key={currency}
                  value={currency}
                  isSelected={currency === currencyCode}
                >
                  {currency}
                </SelectOption>
              ))}
            </SelectList>
          </Select>
        </FormGroup>
      </StackItem>
      <StackItem>
        <FormGroup label={t('Tenant filter')} fieldId="provider-rate-tenant">
          <Select
            id="provider-rate-tenant-select"
            isOpen={isTenantOpen}
            selected={tenantId ?? ''}
            onSelect={(_event, value) => {
              if (typeof value === 'string') {
                onTenantChange(value || undefined);
              }
              setIsTenantOpen(false);
            }}
            onOpenChange={setIsTenantOpen}
            toggle={(toggleRef) => (
              <MenuToggle
                ref={toggleRef}
                id="provider-rate-tenant"
                onClick={() => setIsTenantOpen((open) => !open)}
                isExpanded={isTenantOpen}
                aria-label={t('Tenant filter')}
              >
                {selectedTenant?.name ?? t('No tenant filter')}
              </MenuToggle>
            )}
            shouldFocusToggleOnSelect
            aria-label={t('Tenant filter')}
          >
            <SelectList>
              <SelectOption value="" isSelected={!tenantId}>
                {t('No tenant filter')}
              </SelectOption>
              {tenants.map((tenant) => (
                <SelectOption key={tenant.id} value={tenant.id} isSelected={tenant.id === tenantId}>
                  {tenant.name}
                </SelectOption>
              ))}
            </SelectList>
          </Select>
        </FormGroup>
      </StackItem>
    </Stack>
  );
};

export default ProviderRatesFilters;
