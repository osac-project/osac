import { useCallback, useState } from 'react';
import { useNavigate } from 'react-router-dom';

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
  submitTenantWizard,
} from './submit';
import type { TenantValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';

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
  const navigate = useNavigate();
  const [billingLinkError, setBillingLinkError] = useState<string>();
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

  const performSubmit = async (
    values: TenantValues,
    confirmedAssignment?: TenantBillingAssignment,
  ) => {
    setBillingLinkError(undefined);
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
        setBillingLinkError(outcome.message);
        return;
      }
      if (outcome.warning) {
        navigate(outcome.to, { state: { billingCreationWarning: outcome.warning } });
        return;
      }
      navigate(outcome.to);
    } catch {
      // The footer alert shows the mutation error.
    }
  };

  return { performSubmit, billingLinkError, createError, updateError, handleErrorReset };
};
