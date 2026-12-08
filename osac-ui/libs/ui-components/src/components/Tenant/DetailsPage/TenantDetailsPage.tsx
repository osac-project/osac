import { useLocation, useParams } from 'react-router-dom';

import { Tenants } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';

import { TENANTS_LIST_PATH } from '../routes';
import type { TenantBillingCreationWarningData } from './TenantBillingCreationWarning';
import TenantDetailsPageContent from './TenantDetailsPageContent';
import { useTranslation } from '../../../hooks/useTranslation';
import ResourceDetailsPage from '../../Resource/ResourceDetailsPage';
import { useTenantBilling } from '../useTenantBilling';

const TenantDetailsPage = () => {
  const { t } = useTranslation();
  const { id = '' } = useParams<{ id: string }>();
  const location = useLocation();
  const billingCreationWarning = (
    location.state as { billingCreationWarning?: TenantBillingCreationWarningData } | null
  )?.billingCreationWarning;
  const { data, isLoading, error, refetch } = useGetResource(
    Tenants,
    { id },
    { enabled: Boolean(id) },
  );
  const billing = useTenantBilling(id);

  return (
    <ResourceDetailsPage
      error={error}
      found={!!data?.object}
      isLoading={isLoading}
      parentLabel={t('Tenants')}
      parentTo={TENANTS_LIST_PATH}
      refetch={refetch}
      resourceLabel={t('tenant')}
      cardCount={2}
    >
      {data?.object && (
        <TenantDetailsPageContent
          tenant={data.object}
          billing={billing}
          billingCreationWarning={billingCreationWarning}
        />
      )}
    </ResourceDetailsPage>
  );
};

export default TenantDetailsPage;
