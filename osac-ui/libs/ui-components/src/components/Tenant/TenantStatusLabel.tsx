import type { TFunction } from 'i18next';

import type { Tenant } from '@osac/types/private';
import { TenantState } from '@osac/types/private';

import {
  ResourceStatusLabel,
  type StatusLabelProps,
} from '../../components/Resource/ResourceStatusLabel';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantStatusLabelProps {
  tenant: Pick<Tenant, 'metadata' | 'status'>;
}

const tenantStatusMap = (t: TFunction): Record<TenantState, StatusLabelProps> => ({
  [TenantState.SYNCED]: {
    status: 'ready',
    text: t('Synced'),
  },
  [TenantState.FAILED]: {
    status: 'failed',
    text: t('Failed'),
  },
  [TenantState.PENDING]: {
    status: 'progressing',
    text: t('Pending'),
  },
  [TenantState.UNSPECIFIED]: {
    status: 'unspecified',
    text: t('Unspecified'),
  },
});

export const tenantSyncStateLabelText = (state: TenantState | undefined, t: TFunction): string => {
  return tenantStatusMap(t)[state ?? TenantState.UNSPECIFIED].text;
};

const TenantStatusLabel = ({ tenant }: TenantStatusLabelProps) => {
  const { t } = useTranslation();

  const statusMap = tenantStatusMap(t);
  const status: StatusLabelProps = tenant.metadata?.deletionTimestamp
    ? { status: 'progressing', text: t('Deleting') }
    : statusMap[tenant.status?.state ?? TenantState.UNSPECIFIED];

  return <ResourceStatusLabel {...status} />;
};

export default TenantStatusLabel;
