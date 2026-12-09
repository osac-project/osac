import { Alert } from '@patternfly/react-core';

import type { BillingAssignmentAlert } from './billingAssignment';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';

interface BillingAssignmentErrorAlertProps {
  alert: BillingAssignmentAlert;
}

const BillingAssignmentErrorAlert = ({ alert }: BillingAssignmentErrorAlertProps) => {
  const { t } = useTranslation();

  if (alert.variant === 'warning') {
    return (
      <Alert variant="warning" title={alert.title} isInline>
        {alert.message}
      </Alert>
    );
  }

  return (
    <Alert variant="danger" title={t('Billing assignment failed')} isInline>
      {getErrorMessage(alert.error)}
    </Alert>
  );
};

export default BillingAssignmentErrorAlert;
