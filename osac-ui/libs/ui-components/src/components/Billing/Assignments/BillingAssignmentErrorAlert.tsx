import { Alert, AlertGroup } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';

export type BillingAssignmentAlert =
  | { variant: 'warning'; title: string; message: string }
  | { variant: 'danger'; error: unknown };

interface BillingAssignmentErrorAlertProps {
  alert: BillingAssignmentAlert;
}

const BillingAssignmentErrorAlert = ({ alert }: BillingAssignmentErrorAlertProps) => {
  const { t } = useTranslation();

  if (alert.variant === 'warning') {
    return (
      <AlertGroup isLiveRegion>
        <Alert variant="warning" title={alert.title} isInline>
          {alert.message}
        </Alert>
      </AlertGroup>
    );
  }

  return (
    <AlertGroup isLiveRegion>
      <Alert variant="danger" title={t('Billing assignment failed')} isInline>
        {getErrorMessage(alert.error)}
      </Alert>
    </AlertGroup>
  );
};

export default BillingAssignmentErrorAlert;
