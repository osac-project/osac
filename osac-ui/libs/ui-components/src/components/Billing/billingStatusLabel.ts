import type { TFunction } from 'i18next';

import { BillingAccountState, TenantBillingAssignmentConnectionState } from '@osac/types/private';

import type { StatusLabelProps } from '../Resource/ResourceStatusLabel';
import {
  billingAccountStateLabel,
  tenantBillingAssignmentStateLabel,
} from '../Tenant/billing-account';

export const billingAccountStatusLabel = (
  state: BillingAccountState | undefined,
  t: TFunction,
): StatusLabelProps => {
  const text = billingAccountStateLabel(state, t);
  switch (state) {
    case BillingAccountState.ACTIVE:
      return { status: 'ready', text };
    case BillingAccountState.INACTIVE:
      return { status: 'failed', text };
    default:
      return { status: 'unspecified', text };
  }
};

export const billingAssignmentStatusLabel = (
  state: TenantBillingAssignmentConnectionState | undefined,
  t: TFunction,
): StatusLabelProps => {
  const text = tenantBillingAssignmentStateLabel(state, t);
  switch (state) {
    case TenantBillingAssignmentConnectionState.PENDING:
      return { status: 'progressing', text };
    case TenantBillingAssignmentConnectionState.CONNECTED:
      return { status: 'ready', text };
    case TenantBillingAssignmentConnectionState.FAILED:
      return { status: 'failed', text };
    default:
      return { status: 'unspecified', text };
  }
};
