import { useCallback, useState } from 'react';

import {
  BillingAccounts,
  type TenantBillingAssignment,
  TenantBillingAssignments,
  Tenants,
} from '@osac/types/private';
import { useCreateResource, useUpdateResource } from '@osac/ui-components/api/use-resource';

import {
  type TenantBillingFlowDeps,
  type TenantBillingFlowState,
  type TenantBillingSubmitContext,
  type TenantBillingSubmitOutcome,
  submitTenantWizard,
} from './submit';
import type { TenantValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import type { TenantBillingCreationWarningData } from '../DetailsPage/TenantBillingCreationWarning';

interface TenantSubmitOptions {
  context: TenantBillingSubmitContext;
  refetchAccounts: TenantBillingFlowDeps['refetchAccounts'];
  refetchAssignments: TenantBillingFlowDeps['refetchAssignments'];
  getBillingState: () => TenantBillingFlowState;
}

export const useTenantSubmit = ({
  context,
  refetchAccounts,
  refetchAssignments,
  getBillingState,
}: TenantSubmitOptions) => {
  const { t } = useTranslation();
  const [billingLinkWarning, setBillingLinkWarning] = useState<TenantBillingCreationWarningData>();
  const createBillingAssignment = useCreateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });
  const updateBillingAssignment = useUpdateResource(TenantBillingAssignments, {
    invalidate: [BillingAccounts],
  });
  const {
    mutateAsync: createTenant,
    error: createError,
    reset: resetCreateError,
  } = useCreateResource(Tenants);
  const {
    mutateAsync: updateTenant,
    error: updateError,
    reset: resetUpdateError,
  } = useUpdateResource(Tenants);

  const handleErrorReset = useCallback(() => {
    resetCreateError();
    resetUpdateError();
  }, [resetCreateError, resetUpdateError]);

  const submit = async (
    values: TenantValues,
    confirmedAssignment?: TenantBillingAssignment,
  ): Promise<TenantBillingSubmitOutcome | undefined> => {
    setBillingLinkWarning(undefined);
    try {
      const outcome = await submitTenantWizard(
        {
          t,
          refetchAccounts,
          refetchAssignments,
          createAssignment: createBillingAssignment.mutateAsync,
          updateAssignment: updateBillingAssignment.mutateAsync,
          createTenant,
          updateTenant,
          resetUpdateError,
        },
        context,
        getBillingState(),
        { values, confirmedAssignment },
      );
      if (outcome.kind === 'link-error') {
        setBillingLinkWarning(outcome.warning);
      }
      return outcome;
    } catch {
      // The footer alert shows the mutation error.
      return undefined;
    }
  };

  return { submit, billingLinkWarning, createError, updateError, handleErrorReset };
};
