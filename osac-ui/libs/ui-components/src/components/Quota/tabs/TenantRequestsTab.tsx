import { useState } from 'react';
import { Button, Stack, StackItem } from '@patternfly/react-core';

import QuotaRequestDialog from '@osac/ui-components/components/Quota/dialogs/QuotaRequestDialog';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaRequestsTable from '../tables/QuotaRequestsTable';

const TenantRequestsTab = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const [requestOpen, setRequestOpen] = useState(false);

  return (
    <Stack hasGutter>
      <StackItem>
        <Button variant="secondary" onClick={() => setRequestOpen(true)}>
          {t('Request quota increase')}
        </Button>
      </StackItem>
      <StackItem>
        <QuotaRequestsTable tenant={tenantId} canReview={false} canWithdraw />
      </StackItem>
      {requestOpen ? (
        <QuotaRequestDialog onClose={() => setRequestOpen(false)} tenant={tenantId} />
      ) : null}
    </Stack>
  );
};

export default TenantRequestsTab;
