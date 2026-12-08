import type { TFunction } from 'i18next';

import {
  type SpendProvisioningEligibility,
  type SpendState,
  eligibilityLabel,
  spendStatusLabel,
} from '../../api/v1/spend-status';
import type { StatusLabelProps } from '../Resource/ResourceStatusLabel';

export const spendStatusLabelProps = (
  state: SpendState | undefined,
  t: TFunction,
): StatusLabelProps => {
  const text = spendStatusLabel(state, t);
  switch (state) {
    case 'SPEND_STATE_FUNDED':
      return { status: 'ready', text };
    case 'SPEND_STATE_LOW':
      return { status: 'progressing', text };
    case 'SPEND_STATE_DEPLETED':
      return { status: 'failed', text };
    default:
      return { status: 'unspecified', text };
  }
};

export const spendEligibilityLabelProps = (
  eligibility: SpendProvisioningEligibility | undefined,
  t: TFunction,
): StatusLabelProps => {
  const text = eligibilityLabel(eligibility, t);
  switch (eligibility) {
    case 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE':
      return { status: 'ready', text };
    case 'SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE':
      return { status: 'failed', text };
    default:
      return { status: 'unspecified', text };
  }
};
