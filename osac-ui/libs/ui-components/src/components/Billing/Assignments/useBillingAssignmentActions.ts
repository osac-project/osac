import { useState } from 'react';

import {
  BillingAccounts,
  type TenantBillingAssignment,
  TenantBillingAssignments,
} from '@osac/types/private';

import {
  type BillingAssignmentAlert,
  assignmentUpdateObject,
  isCurrentAssignment,
  refetchBillingLists,
} from './billingAssignment';
import { useUpdateResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { tenantBillingAssignmentStateLabel } from '../billingAccount';

interface BillingAssignmentActionsOptions {
  refetchAccounts: Parameters<typeof refetchBillingLists>[0];
  refetchAssignments: Parameters<typeof refetchBillingLists>[1];
}

export const useBillingAssignmentActions = ({
  refetchAccounts,
  refetchAssignments,
}: BillingAssignmentActionsOptions) => {
  const { t } = useTranslation();
  const updateAssignment = useUpdateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });
  const [operationAlert, setOperationAlert] = useState<BillingAssignmentAlert>();
  const [operationResult, setOperationResult] = useState('');
  const [resubmittingAssignmentId, setResubmittingAssignmentId] = useState('');

  const refreshBillingLists = () => refetchBillingLists(refetchAccounts, refetchAssignments);

  const beginOperation = () => {
    setOperationAlert(undefined);
    setOperationResult('');
  };

  const failOperation = async (error: unknown) => {
    setOperationAlert({ variant: 'danger', error });
    await refreshBillingLists();
  };

  const resubmitAssignment = async (assignment: TenantBillingAssignment) => {
    beginOperation();
    setResubmittingAssignmentId(assignment.id);
    try {
      const accountId = assignment.spec?.billingAccount?.id;
      if (!assignment.id || !accountId || !isCurrentAssignment(assignment)) {
        setOperationAlert({
          variant: 'warning',
          title: t('Billing assignment changed'),
          message: t(
            'This assignment is no longer current. Refresh the billing page before re-submitting it.',
          ),
        });
        return;
      }
      const response = await updateAssignment.mutateAsync({
        object: assignmentUpdateObject(assignment, accountId),
      });
      setOperationResult(
        t('Assignment re-submitted: {{state}}', {
          state: tenantBillingAssignmentStateLabel(response.object?.status?.connectionState, t),
        }),
      );
    } catch (error) {
      await failOperation(error);
    } finally {
      setResubmittingAssignmentId('');
    }
  };

  return {
    operationAlert,
    operationResult,
    isSubmitting: updateAssignment.isPending,
    resubmittingAssignmentId,
    resubmitAssignment,
  };
};
