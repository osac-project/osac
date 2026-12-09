import { Alert } from '@patternfly/react-core';

import { assignmentErrorExplanation } from './billingAssignmentErrors';
import { useTranslation } from '../../../hooks/useTranslation';
import type { SafeBillingError } from '../billing-errors';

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
