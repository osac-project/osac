import { Link } from 'react-router-dom';
import { Button } from '@patternfly/react-core';

import type { Tenant } from '@osac/types/private';

import { tenantBillingStepPath } from './routes';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantBillingSetupLinkProps {
  tenant: Tenant;
}

const TenantBillingSetupLink = ({ tenant }: TenantBillingSetupLinkProps) => {
  const { t } = useTranslation();

  return (
    <Button
      variant="link"
      isInline
      component={(props) => <Link {...props} to={tenantBillingStepPath(tenant.id)} />}
    >
      {t('Billing pending')}
    </Button>
  );
};

export default TenantBillingSetupLink;
