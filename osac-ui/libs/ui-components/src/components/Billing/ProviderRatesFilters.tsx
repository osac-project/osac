import { useState } from 'react';
import {
  FormGroup,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
  TextInput,
} from '@patternfly/react-core';

import type { ProviderRateService } from '../../api/v1/provider-rate-card-items';
import { useTranslation } from '../../hooks/useTranslation';

export interface ProviderRateTenant {
  id: string;
  name: string;
}

interface ProviderRatesFiltersProps {
  service: ProviderRateService;
  onServiceChange: (service: ProviderRateService) => void;
  currencyCode: string;
  onCurrencyCodeChange: (currencyCode: string) => void;
  currencySuggestions: string[];
  tenantId?: string;
  onTenantChange: (tenantId?: string) => void;
  tenants: ProviderRateTenant[];
}

const ProviderRatesFilters = ({
  service,
  onServiceChange,
  currencyCode,
  onCurrencyCodeChange,
  currencySuggestions,
  tenantId,
  onTenantChange,
  tenants,
}: ProviderRatesFiltersProps) => {
  const { t } = useTranslation();
  const [isTenantOpen, setIsTenantOpen] = useState(false);
  const [isCurrencySuggestionsOpen, setIsCurrencySuggestionsOpen] = useState(false);
  const selectedTenant = tenants.find((tenant) => tenant.id === tenantId);

  return (
    <Stack hasGutter>
      <StackItem>
        <Tabs
          activeKey={service}
          onSelect={(_event, key) => {
            if (key === 'compute_instance' || key === 'cluster') {
              onServiceChange(key);
            }
          }}
          aria-label={t('Provider rate service')}
        >
          <Tab
            eventKey="compute_instance"
            title={<TabTitleText>{t('Virtual machine')}</TabTitleText>}
          />
          <Tab eventKey="cluster" title={<TabTitleText>{t('Cluster')}</TabTitleText>} />
        </Tabs>
      </StackItem>
      <StackItem>
        <FormGroup label={t('Currency code')} fieldId="provider-rate-currency">
          <TextInput
            id="provider-rate-currency"
            aria-label={t('Currency code')}
            value={currencyCode}
            onChange={(_event, value) => onCurrencyCodeChange(value)}
          />
        </FormGroup>
        {currencySuggestions.length > 0 && (
          <>
            <Select
              isOpen={isCurrencySuggestionsOpen}
              onOpenChange={setIsCurrencySuggestionsOpen}
              onSelect={(_event, value) => {
                if (typeof value === 'string') {
                  onCurrencyCodeChange(value);
                }
                setIsCurrencySuggestionsOpen(false);
              }}
              toggle={(toggleRef) => (
                <MenuToggle
                  ref={toggleRef}
                  onClick={() => setIsCurrencySuggestionsOpen((open) => !open)}
                  isExpanded={isCurrencySuggestionsOpen}
                >
                  {t('Currency suggestions')}
                </MenuToggle>
              )}
              aria-label={t('Currency suggestions')}
            >
              <SelectList>
                {currencySuggestions.map((suggestion) => (
                  <SelectOption key={suggestion} value={suggestion}>
                    {suggestion}
                  </SelectOption>
                ))}
              </SelectList>
            </Select>
            <div>{t('Suggestions are drawn from billing accounts and are not authoritative.')}</div>
          </>
        )}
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
