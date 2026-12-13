import { useMemo } from 'react';

import { QuotaUsage } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useSession } from '@osac/ui-components/hooks/use-session';

import QuotaThresholdsTable from '../tables/QuotaThresholdsTable';
import { describeQuotaDimensions, filterQuotaDimensions } from '../utils/quotaDimensions';

const TenantThresholdsTab = () => {
  const { tenantId, enabledServices } = useSession();
  const { data, isLoading, error } = useGetResource(
    QuotaUsage,
    { tenant: tenantId },
    { enabled: tenantId !== '' },
  );
  const usage = data?.report;

  // A threshold needs a limit to watch, so it only offers the dimensions the
  // tenant usage report already prices with a positive limit.
  const suggestedDimensions = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions(
          (usage?.dimensions ?? [])
            .filter((dimension) => dimension.limit > 0n)
            .map((dimension) => dimension.dimension),
        ),
        enabledServices,
      ).map((dimension) => dimension.id),
    [enabledServices, usage?.dimensions],
  );

  return (
    <ListPageBody isLoading={isLoading} error={error}>
      <QuotaThresholdsTable tenant={tenantId} suggestedDimensions={suggestedDimensions} />
    </ListPageBody>
  );
};

export default TenantThresholdsTab;
