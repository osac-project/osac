import { EmptyState, EmptyStateBody } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';
import QueryErrorState from '../Resource/QueryErrorState';

export type ProviderRatesStateKind =
  | 'currency_prompt'
  | 'empty'
  | 'billing_not_configured'
  | 'tenant_unavailable'
  | 'tenant_filter_unavailable'
  | 'provider_unavailable'
  | 'permission_denied'
  | 'error';

interface ProviderRatesStateProps {
  kind: ProviderRatesStateKind;
  error?: unknown;
}

const ProviderRatesState = ({ kind, error }: ProviderRatesStateProps) => {
  const { t } = useTranslation();
  const copy: Partial<Record<ProviderRatesStateKind, { title: string; body: string }>> = {
    currency_prompt: {
      title: t('Enter a currency to view provider rates'),
      body: t('Enter a currency code to load the provider rates for this service.'),
    },
    empty: {
      title: t('No provider rates found'),
      body: t('The provider returned no rates for this service and currency.'),
    },
    billing_not_configured: {
      title: t('Billing is not configured'),
      body: t('Billing is not configured for this deployment.'),
    },
    tenant_unavailable: {
      title: t('Tenant has no connected billing account'),
      body: t('Select a tenant with exactly one connected billing account to filter rates.'),
    },
    tenant_filter_unavailable: {
      title: t('Tenant rate filtering is not available'),
      body: t('This OSAC deployment does not support tenant-filtered rate lookups yet.'),
    },
    provider_unavailable: {
      title: t('Provider rates are temporarily unavailable'),
      body: t('The billing provider could not return rates. Try again later.'),
    },
    permission_denied: {
      title: t('Permission denied'),
      body: t('You do not have permission to view provider rates.'),
    },
    error: {
      title: t('Unable to load provider rates'),
      body: t('Provider rates could not be loaded. Try again later.'),
    },
  };
  const stateCopy = copy[kind];
  if (!stateCopy) {
    return null;
  }

  if (kind === 'currency_prompt' || kind === 'empty') {
    return (
      <EmptyState titleText={stateCopy.title} headingLevel="h2">
        <EmptyStateBody>{stateCopy.body}</EmptyStateBody>
      </EmptyState>
    );
  }

  return (
    <QueryErrorState
      error={error}
      title={stateCopy.title}
      headingLevel="h2"
      body={stateCopy.body}
    />
  );
};

export default ProviderRatesState;
