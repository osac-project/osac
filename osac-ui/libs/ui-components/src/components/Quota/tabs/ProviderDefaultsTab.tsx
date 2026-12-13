import { useMemo } from 'react';

import { useSession } from '@osac/ui-components/hooks/use-session';

import QuotaDefaultsTable from '../tables/QuotaDefaultsTable';
import { filterQuotaDimensions, quotaDimensionCatalog } from '../utils/quotaDimensions';

const ProviderDefaultsTab = () => {
  const { enabledServices } = useSession();
  const dimensions = useMemo(
    () => filterQuotaDimensions(quotaDimensionCatalog(), enabledServices),
    [enabledServices],
  );

  return <QuotaDefaultsTable dimensions={dimensions} />;
};

export default ProviderDefaultsTab;
