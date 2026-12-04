import { useState } from 'react';

import type { TenantBillingAssignment } from '@osac/types/private';

import {
  assignmentUpdateObject,
  isCurrentAssignment,
  refetchBillingLists,
} from './billingAssignment';
import {
  useBillingAccounts,
  useTenantBillingAssignments,
  useUpdateTenantBillingAssignment,
} from '../../api/v1/billing';
import { tenantBillingAssignmentStateLabel } from '../../api/v1/billing-account';
import { type SafeBillingError, mapBillingConnectError } from '../../api/v1/billing-errors';
import { useTranslation } from '../../hooks/useTranslation';

interface BillingAssignmentActionsOptions {
  refetchAccounts: ReturnType<typeof useBillingAccounts>['refetch'];
  refetchAssignments: ReturnType<typeof useTenantBillingAssignments>['refetch'];
}

export const useBillingAssignmentActions = ({
  refetchAccounts,
  refetchAssignments,
}: BillingAssignmentActionsOptions) => {
  const { t } = useTranslation();
  const updateAssignment = useUpdateTenantBillingAssignment();
  const [operationError, setOperationError] = useState<SafeBillingError>();
  const [operationResult, setOperationResult] = useState('');
  const [isSubmitting, setIsSubmitting] = useState(false);
  const [resubmittingAssignmentId, setResubmittingAssignmentId] = useState('');

  const refreshBillingLists = () => refetchBillingLists(refetchAccounts, refetchAssignments);

  const beginOperation = () => {
    setOperationError(undefined);
    setOperationResult('');
    setIsSubmitting(true);
  };

  const failOperation = async (error: unknown) => {
    setOperationError(mapBillingConnectError(error));
    await refreshBillingLists();
  };

  const resubmitAssignment = async (assignment: TenantBillingAssignment) => {
    beginOperation();
    setResubmittingAssignmentId(assignment.id);
    try {
      const accountId = assignment.spec?.billingAccount?.id;
      if (!assignment.id || !accountId || !isCurrentAssignment(assignment)) {
        setOperationError({ kind: 'conflict', reasonCode: 'BILLING_OPERATION_RETRY' });
        return;
      }
      const response = await updateAssignment.mutateAsync(
        assignmentUpdateObject(assignment, accountId),
      );
      setOperationResult(
        t('Assignment re-submitted: {{state}}', {
          state: tenantBillingAssignmentStateLabel(response.object?.status?.connectionState, t),
        }),
      );
    } catch (error) {
      await failOperation(error);
    } finally {
      setIsSubmitting(false);
      setResubmittingAssignmentId('');
    }
  };

  return {
    operationError,
    operationResult,
    isSubmitting,
    resubmittingAssignmentId,
    resubmitAssignment,
  };
};
