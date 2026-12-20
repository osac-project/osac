import { EmptyState, EmptyStateBody } from '@patternfly/react-core';

import { useSpendStatus } from '../../api/v1/spend-status';
import SpendStatusCard from '../../components/Billing/SpendStatusCard';
import ListPage from '../../components/Page/ListPage';
import ListPageBody from '../../components/Page/ListPageBody';
import QueryErrorState from '../../components/Resource/QueryErrorState';
import { useSession } from '../../hooks/use-session';
import { useTranslation } from '../../hooks/useTranslation';

/**
 * The tenant's own spend status: balance, remaining funds, state and the age
 * of the answer. Authorized by fulfillment-service for the selected tenant.
 */
export const TenantSpendStatusPage = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const statusQuery = useSpendStatus(tenantId || undefined);

  const renderBody = () => {
    if (!tenantId) {
      return (
        <EmptyState titleText={t('No tenant is selected')} headingLevel="h2">
          <EmptyStateBody>{t('A tenant is required to read the spend status.')}</EmptyStateBody>
        </EmptyState>
      );
    }
    if (statusQuery.isLoading) {
      return <ListPageBody isLoading />;
    }
    if (statusQuery.error) {
      return (
        <QueryErrorState
          error={statusQuery.error}
          mode="page"
          title={t('Could not read the spend status')}
          onRetry={() => void statusQuery.refetch()}
        />
      );
    }
    return statusQuery.data ? <SpendStatusCard status={statusQuery.data} /> : null;
  };

  return (
    <ListPage
      title={t('Spend status')}
      description={t('Your balance and remaining funds, read live from the billing provider.')}
    >
      {renderBody()}
    </ListPage>
  );
};
