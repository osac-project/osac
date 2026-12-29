import { Link } from 'react-router-dom';
import { Alert } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import { tenantBillingStepPath } from '../routes';

export interface TenantBillingCreationWarningData {
  state: 'pending' | 'failed';
  message: string;
  /** Set when the link failed and the stored manual ID it replaced was not put back. */
  unrestoredExternalBillingId?: string;
}

interface TenantBillingCreationWarningProps {
  warning: TenantBillingCreationWarningData;
  tenantId: string;
}

const TenantBillingCreationWarning = ({ warning, tenantId }: TenantBillingCreationWarningProps) => {
  const { t } = useTranslation();

  if (warning.unrestoredExternalBillingId) {
    return (
      <Alert
        variant="danger"
        title={t('Tenant saved, but its external billing ID was not restored')}
        isInline
      >
        <p>
          {t(
            'The billing account could not be linked, and external billing ID {{billingId}} was not restored.',
            { billingId: warning.unrestoredExternalBillingId },
          )}
        </p>
        <p>{warning.message}</p>
        <p>{t('Edit the tenant and enter the external billing ID again in the Billing step.')}</p>
        <p>
          <Link to={tenantBillingStepPath(tenantId)}>{t('Edit tenant billing')}</Link>
        </p>
        <Link to="/admin/billing">{t('Administration > Billing')}</Link>
      </Alert>
    );
  }

  const isPending = warning.state === 'pending';

  return (
    <Alert
      variant={isPending ? 'warning' : 'danger'}
      title={
        isPending
          ? t('Tenant saved, but the billing assignment is pending')
          : t('Tenant saved, but the billing assignment failed')
      }
      isInline
    >
      <p>{warning.message}</p>
      <p>
        {isPending
          ? t('Open Administration > Billing to review or complete the pending assignment.')
          : t('Open Administration > Billing to review the failed assignment.')}
      </p>
      <Link to="/admin/billing">{t('Administration > Billing')}</Link>
    </Alert>
  );
};

export default TenantBillingCreationWarning;
