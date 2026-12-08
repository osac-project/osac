import type { TFunction } from 'i18next';

import { TenantState } from '@osac/types/private';

import {
  type TenantActivationBilling,
  type TenantActivationStatus,
  deriveTenantActivationStatus,
} from './tenantActivation';
import {
  ResourceStatusLabel,
  StatusLabelProps,
} from '../../components/Resource/ResourceStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantStatusLabelProps {
  tenantId: string;
  state?: TenantState;
  billing: TenantActivationBilling;
}

const tenantActivationStatusMap = (
  t: TFunction,
): Record<TenantActivationStatus, StatusLabelProps> => ({
  active: {
    status: 'ready',
    text: t('Active'),
  },
  failed: {
    status: 'failed',
    text: t('Failed'),
  },
  pending: {
    status: 'progressing',
    text: t('Pending activation'),
  },
  'billing-setup': {
    status: 'progressing',
    text: t('Billing setup needed'),
  },
  loading: {
    status: 'unspecified',
    text: t('Unspecified'),
  },
  error: {
    status: 'failed',
    text: t('Billing unavailable'),
  },
});

export const tenantSyncStateLabelText = (state: TenantState | undefined, t: TFunction): string => {
  switch (state) {
    case TenantState.SYNCED:
      return t('Synced');
    case TenantState.PENDING:
      return t('Pending');
    case TenantState.FAILED:
      return t('Failed');
    default:
      return t('Unspecified');
  }
};

const TenantStatusLabel = ({ tenantId, state, billing }: TenantStatusLabelProps) => {
  const { t } = useTranslation();

  const statusMap = tenantActivationStatusMap(t);

  const activationStatus = deriveTenantActivationStatus(tenantId, state, billing);

  return <ResourceStatusLabel {...statusMap[activationStatus]} />;
};

export default TenantStatusLabel;
