import { Link } from 'react-router-dom';
import { Alert } from '@patternfly/react-core';

import { TenantBillingAssignmentConnectionState } from '@osac/types/private';

import { useTranslation } from '../../../hooks/useTranslation';
import { tenantBillingAssignmentStateLabel } from '../../Billing/billingAccount';

export interface TenantBillingCreationWarningData {
  state: 'pending' | 'failed';
  message: string;
  operation?: 'registered' | 'updated' | 'reassigned';
  /** Set when the link failed and the stored manual ID it replaced was not put back. */
  unrestoredExternalBillingId?: string;
}

interface TenantBillingCreationWarningProps {
  warning: TenantBillingCreationWarningData;
}

const TenantBillingCreationWarning = ({ warning }: TenantBillingCreationWarningProps) => {
  const { t } = useTranslation();

  if (warning.unrestoredExternalBillingId) {
    return (
      <Alert
        variant="danger"
        title={t('Tenant saved, but the stored external billing ID was not restored')}
        isInline
      >
        <p>
          {t(
            'The billing account could not be linked or verified, and the stored external billing ID {{billingId}} was not put back.',
            { billingId: warning.unrestoredExternalBillingId },
          )}
        </p>
        <p>{warning.message}</p>
        <p>
          {t(
            'Restore the ID through the Fulfillment API before this tenant is billed, then check the assignment on the Billing page.',
          )}
        </p>
        <Link to="/admin/billing">{t('Billing page')}</Link>
      </Alert>
    );
  }

  const wasReassignmentRefused = warning.operation === 'reassigned' && warning.state === 'failed';
  const wasSaved = warning.operation === 'updated' || warning.operation === 'reassigned';
  const stateLabel = wasReassignmentRefused
    ? t('Billing account not reassigned')
    : warning.state === 'pending'
      ? tenantBillingAssignmentStateLabel(TenantBillingAssignmentConnectionState.PENDING, t)
      : tenantBillingAssignmentStateLabel(TenantBillingAssignmentConnectionState.FAILED, t);

  let title = t('Tenant registered, but billing needs attention');
  if (wasReassignmentRefused) {
    title = t('Tenant saved, but billing account was not reassigned');
  } else if (wasSaved) {
    title = t('Tenant saved, but billing needs attention');
  }

  let intro = t('The tenant was created successfully and was not removed.');
  if (wasReassignmentRefused) {
    intro = t('The tenant changes were saved. The billing account was not reassigned.');
  } else if (wasSaved) {
    intro = t('The tenant was saved successfully.');
  }

  return (
    <Alert variant="warning" title={title} isInline>
      <p>{intro}</p>
      <p>
        <strong>{stateLabel}</strong>
      </p>
      <p>{warning.message}</p>
      <p>
        {warning.state === 'pending'
          ? t('An administrator can finish or re-submit this assignment from the Billing page.')
          : t('An administrator can review the billing assignment from the Billing page.')}
      </p>
      <Link to="/admin/billing">{t('Billing page')}</Link>
    </Alert>
  );
};

export default TenantBillingCreationWarning;
