import { Alert } from '@patternfly/react-core';

import { assignmentErrorExplanation } from './billingAssignmentErrors';
import type { SafeBillingError } from '../../api/v1/billing-errors';
import { useTranslation } from '../../hooks/useTranslation';

interface BillingAssignmentErrorAlertProps {
  error: SafeBillingError;
}

const BillingAssignmentErrorAlert = ({ error }: BillingAssignmentErrorAlertProps) => {
  const { t } = useTranslation();

  return (
    <Alert variant="danger" title={t('Billing assignment failed')} isInline>
      {error.reasonCode && <p>{t('Reason code: {{code}}', { code: error.reasonCode })}</p>}
      <p>{assignmentErrorExplanation(error, t)}</p>
    </Alert>
  );
};

export default BillingAssignmentErrorAlert;
