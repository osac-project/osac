import { EmptyStateBody } from '@patternfly/react-core';

import { billingLoadErrorExplanation } from './billingAssignmentErrors';
import { mapBillingConnectError } from '../../api/v1/billing-errors';
import { useTranslation } from '../../hooks/useTranslation';
import QueryErrorState from '../Resource/QueryErrorState';

interface BillingErrorStateProps {
  title: string;
  error: unknown;
}

const BillingErrorState = ({ title, error }: BillingErrorStateProps) => {
  const { t } = useTranslation();
  const safeError = mapBillingConnectError(error);

  return (
    <QueryErrorState
      error={error}
      title={title}
      headingLevel="h2"
      body={
        <>
          <EmptyStateBody>{billingLoadErrorExplanation(safeError, t)}</EmptyStateBody>
          {safeError.reasonCode && (
            <EmptyStateBody>
              {t('Reason code: {{code}}', { code: safeError.reasonCode })}
            </EmptyStateBody>
          )}
        </>
      }
    />
  );
};

export default BillingErrorState;
