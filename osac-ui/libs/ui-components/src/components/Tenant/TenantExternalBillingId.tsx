import { useNavigate } from 'react-router-dom';
import { Button, Stack, StackItem } from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { tenantBillingStepPath } from './routes';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantExternalBillingIdProps {
  tenant: Tenant;
  display?: 'all' | 'value' | 'action';
}

const TenantExternalBillingId = ({ tenant, display = 'all' }: TenantExternalBillingIdProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const externalBillingId = tenant.spec?.externalBillingId;
  const tenantName = tenant.metadata?.name ?? tenant.id;
  const openBillingStep = () => navigate(tenantBillingStepPath(tenant.id));
  const action = (
    <Button
      variant="link"
      isInline
      onClick={openBillingStep}
      aria-label={
        externalBillingId
          ? t('Edit external billing ID for {{name}}', { name: tenantName })
          : t('Add external billing ID for {{name}}', { name: tenantName })
      }
    >
      {externalBillingId ? t('Edit') : t('Add external billing ID')}
    </Button>
  );

  if (display === 'action') {
    return action;
  }

  if (!externalBillingId) {
    return display === 'value' ? null : action;
  }

  if (display === 'value') {
    return externalBillingId;
  }

  return (
    <Stack>
      <StackItem>{externalBillingId}</StackItem>
      <StackItem>{action}</StackItem>
    </Stack>
  );
};

export default TenantExternalBillingId;
