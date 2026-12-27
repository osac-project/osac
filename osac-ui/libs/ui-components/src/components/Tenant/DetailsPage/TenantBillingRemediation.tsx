import { Alert, StackItem } from '@patternfly/react-core';

import { hasPendingRemediation } from '../../Billing/Assignments/billingAssignment';
import BillingAssignmentErrorAlert from '../../Billing/Assignments/BillingAssignmentErrorAlert';
import PendingBillingAssignmentPanel from '../../Billing/Assignments/PendingBillingAssignmentPanel';
import { useBillingAssignmentActions } from '../../Billing/Assignments/useBillingAssignmentActions';
import { currentTenantAssignment } from '../tenantBilling';
import type { TenantBilling } from '../useTenantBilling';

interface TenantBillingRemediationProps {
  tenantId: string;
  billing: TenantBilling;
}

const TenantBillingRemediation = ({ tenantId, billing }: TenantBillingRemediationProps) => {
  const actions = useBillingAssignmentActions({
    refetchAccounts: billing.refetchAccounts,
    refetchAssignments: billing.refetchAssignments,
  });
  const { operationAlert, operationResult, isSubmitting, resubmittingAssignmentId } = actions;
  const assignment = currentTenantAssignment(tenantId, billing.assignments);
  const canResubmit = !billing.isLoading && !billing.listError;
  const account = billing.accounts?.find(
    (candidate) => candidate.id === assignment?.spec?.billingAccount?.id,
  );

  return (
    <>
      {operationAlert ? (
        <StackItem>
          <BillingAssignmentErrorAlert alert={operationAlert} />
        </StackItem>
      ) : null}
      {operationResult ? (
        <StackItem>
          <Alert variant="success" title={operationResult} isInline />
        </StackItem>
      ) : null}
      {assignment && canResubmit && hasPendingRemediation(assignment) ? (
        <StackItem>
          <PendingBillingAssignmentPanel
            assignment={assignment}
            account={account}
            isSubmitting={isSubmitting && resubmittingAssignmentId === assignment.id}
            onResubmit={(current) => void actions.resubmitAssignment(current)}
          />
        </StackItem>
      ) : null}
    </>
  );
};

export default TenantBillingRemediation;
