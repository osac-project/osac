import { EmptyState, EmptyStateBody } from '@patternfly/react-core';

import { CatalogPricingInputs } from '@osac/types/private';

import { useCatalogPricingInputs } from '../../api/v1/catalog-pricing-inputs';
import CatalogPricingInputsTable from '../../components/Billing/CatalogPricingInputsTable';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import UnauthorizedErrorState from '../../components/Resource/UnauthorizedErrorState';
import { usePermissions } from '../../hooks/use-permissions';
import { useTranslation } from '../../hooks/useTranslation';

export const CatalogPricingInputsPage = () => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(CatalogPricingInputs, 'list');
  const query = useCatalogPricingInputs({ enabled: allowed });

  if (!allowed) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  return (
    <ListPage
      title={t('Catalog inventory')}
      description={t(
        'Read-only inventory of the catalog values used for provider pricing. Catalog items link to their details.',
      )}
    >
      <ListPageBody isLoading={query.isLoading}>
        {query.error ? (
          <EmptyState titleText={t('Unable to load catalog inventory')} headingLevel="h2">
            <EmptyStateBody>
              {t('The catalog pricing inputs could not be loaded. Try again later.')}
            </EmptyStateBody>
          </EmptyState>
        ) : (
          <CatalogPricingInputsTable inputs={query.data ?? []} />
        )}
      </ListPageBody>
    </ListPage>
  );
};
