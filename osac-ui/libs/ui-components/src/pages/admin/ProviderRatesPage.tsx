import { useState } from 'react';
import { Bullseye, Spinner, Stack, StackItem } from '@patternfly/react-core';

import {
  BillingProviderState,
  BillingProviderStatuses,
  CatalogPricingInputs,
  ProviderRateCardItems,
  Tenants,
} from '@osac/types/private';

import { useGetResource, useListAllResources } from '../../api/use-resource';
import { mapBillingConnectError } from '../../api/v1/billing-errors';
import { useCatalogPricingInputs } from '../../api/v1/catalog-pricing-inputs';
import { useProviderRateCardItems } from '../../api/v1/provider-rate-card-items';
import ProviderRateCardItemsTable from '../../components/Billing/ProviderRateCardItemsTable';
import ProviderRatesFilters from '../../components/Billing/ProviderRatesFilters';
import ProviderRatesHelp from '../../components/Billing/ProviderRatesHelp';
import ProviderRatesState, {
  type ProviderRatesStateKind,
} from '../../components/Billing/ProviderRatesState';
import ListPage from '../../components/Page/ListPage';
import UnauthorizedErrorState from '../../components/Resource/UnauthorizedErrorState';
import { usePermissions } from '../../hooks/use-permissions';
import { useTranslation } from '../../hooks/useTranslation';

const PROVIDER_UNAVAILABLE_REASONS = new Set([
  'BILLING_PROVIDER_UNAVAILABLE',
  'UNAVAILABLE',
  'TIMEOUT',
]);

const distinctSorted = (values: string[]) =>
  [...new Set(values.filter((value) => value !== ''))].sort((a, b) => a.localeCompare(b));

export const ProviderRatesPage = () => {
  const { t } = useTranslation();
  const { allowed: ratesAllowed } = usePermissions(ProviderRateCardItems, 'list');
  const { allowed: catalogAllowed } = usePermissions(CatalogPricingInputs, 'list');
  const status = useGetResource(
    BillingProviderStatuses,
    {},
    { enabled: ratesAllowed, refetchInterval: false },
  );
  const providerStatus = status.data?.object;
  const isNotConfigured = providerStatus?.state === BillingProviderState.NOT_CONFIGURED;
  const statusPermissionDenied = mapBillingConnectError(status.error).kind === 'permission_denied';
  const [service, setService] = useState('');
  const [currencyCode, setCurrencyCode] = useState('');
  const [tenantId, setTenantId] = useState<string | undefined>();
  const canLoadRates =
    ratesAllowed && !status.isLoading && !isNotConfigured && !statusPermissionDenied;
  const rates = useProviderRateCardItems({
    tenantId,
    enabled: canLoadRates,
  });
  const catalogInputs = useCatalogPricingInputs({ enabled: ratesAllowed && catalogAllowed });
  const tenants = useListAllResources(Tenants, undefined, {
    enabled: ratesAllowed,
    refetchInterval: false,
  });

  const tenantOptions = (tenants.data?.items ?? []).map((tenant) => ({
    id: tenant.id,
    name: tenant.metadata?.name || tenant.id,
  }));
  const loadedItems = rates.data ?? [];
  const serviceOptions = distinctSorted(loadedItems.map((item) => item.service));
  const currencyOptions = distinctSorted(loadedItems.map((item) => item.currencyCode));
  // A selection that is absent after a tenant change falls back to All.
  const selectedService = serviceOptions.includes(service) ? service : '';
  const selectedCurrency = currencyOptions.includes(currencyCode) ? currencyCode : '';
  const visibleItems = loadedItems.filter(
    (item) =>
      (selectedService === '' || item.service === selectedService) &&
      (selectedCurrency === '' || item.currencyCode === selectedCurrency),
  );

  if (!ratesAllowed) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  const stateForError = (error: unknown, tenantSelected: boolean): ProviderRatesStateKind => {
    const safeError = mapBillingConnectError(error);
    if (safeError.kind === 'permission_denied') {
      return 'permission_denied';
    }
    if (safeError.reasonCode === 'BILLING_NOT_CONFIGURED') {
      return 'billing_not_configured';
    }
    if (tenantSelected && safeError.reasonCode === 'BILLING_ACCOUNT_UNAVAILABLE') {
      return 'tenant_unavailable';
    }
    if (tenantSelected && safeError.kind === 'unimplemented') {
      return 'tenant_filter_unavailable';
    }
    if (
      safeError.kind === 'unavailable' ||
      (safeError.reasonCode !== undefined && PROVIDER_UNAVAILABLE_REASONS.has(safeError.reasonCode))
    ) {
      return 'provider_unavailable';
    }
    return 'error';
  };

  const ratesError = rates.error;
  const isLoading = status.isLoading || rates.isLoading;
  let pageState: ProviderRatesStateKind | undefined;
  if (statusPermissionDenied) {
    pageState = 'permission_denied';
  } else if (isNotConfigured) {
    pageState = 'billing_not_configured';
  } else if (ratesError) {
    pageState = stateForError(ratesError, Boolean(tenantId));
  } else if (!isLoading && rates.isSuccess && visibleItems.length === 0) {
    pageState = 'empty';
  }

  return (
    <ListPage title={t('Rates')}>
      <Stack hasGutter>
        <StackItem>
          <ProviderRatesFilters
            service={selectedService}
            onServiceChange={setService}
            services={serviceOptions}
            currencyCode={selectedCurrency}
            onCurrencyCodeChange={setCurrencyCode}
            currencies={currencyOptions}
            tenantId={tenantId}
            onTenantChange={setTenantId}
            tenants={tenantOptions}
            isRatesLoading={isLoading}
            isTenantsLoading={tenants.isLoading}
          />
        </StackItem>
        <StackItem>
          <ProviderRatesHelp />
        </StackItem>
        <StackItem>
          {isLoading ? (
            <Bullseye>
              <Spinner aria-label={t('Loading provider rates')} />
            </Bullseye>
          ) : pageState ? (
            <ProviderRatesState
              kind={pageState}
              error={statusPermissionDenied ? status.error : ratesError}
            />
          ) : (
            <ProviderRateCardItemsTable
              items={visibleItems}
              catalogInputs={catalogInputs.data ?? []}
            />
          )}
        </StackItem>
      </Stack>
    </ListPage>
  );
};
