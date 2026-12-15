import { useParams } from 'react-router-dom';

import { Tenants } from '@osac/types/private';
import { useGetResource } from '@osac/ui-components/api/use-resource';

import { TENANTS_LIST_PATH } from '../routes';
import TenantDetailsPageContent from './TenantDetailsPageContent';
import { useTranslation } from '../../../hooks/useTranslation';
import ResourceDetailsPage from '../../Resource/ResourceDetailsPage';

const TenantDetailsPage = () => {
  const { t } = useTranslation();
  const { id = '' } = useParams<{ id: string }>();
  const { data, isLoading, error, refetch } = useGetResource(
    Tenants,
    { id },
    { enabled: Boolean(id) },
  );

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
      {data?.object && <TenantDetailsPageContent tenant={data.object} />}
    </ResourceDetailsPage>
  );
};

export default TenantDetailsPage;
