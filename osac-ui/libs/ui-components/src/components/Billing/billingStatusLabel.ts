import type { TFunction } from 'i18next';

import { BillingAccountState } from '@osac/types/private';

import { billingAccountStateLabel } from '../../api/v1/billing-account';
import type { StatusLabelProps } from '../Resource/ResourceStatusLabel';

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
