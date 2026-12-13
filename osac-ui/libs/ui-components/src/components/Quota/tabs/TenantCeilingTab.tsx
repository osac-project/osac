import { QuotaUsage } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaUsageTable from '../tables/QuotaUsageTable';

const TenantCeilingTab = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const { data, isLoading, error } = useGetResource(
    QuotaUsage,
    { tenant: tenantId },
    { enabled: tenantId !== '' },
  );

  return (
    <ListPageBody isLoading={isLoading} error={error}>
      <QuotaUsageTable
        dimensions={data?.report?.dimensions ?? []}
        ariaLabel={t('Tenant quota ceiling')}
        emptyMessage={t('No quota dimensions are configured for this tenant.')}
      />
    </ListPageBody>
  );
};

export default TenantCeilingTab;
