import { EmptyState } from '@patternfly/react-core';

import type { ComputeInstanceCondition } from '@osac/types';
import { ConditionStatus } from '@osac/types';

import { useTranslation } from '../../../hooks/useTranslation';

interface VmStorageEmptyStateProps {
  condition?: ComputeInstanceCondition;
}

const VmStorageEmptyState = ({ condition }: VmStorageEmptyStateProps) => {
  const { t } = useTranslation();

  const title =
    !condition || condition.status === ConditionStatus.TRUE
      ? t('No volumes registered.')
      : condition.reason === 'VolumeRegistrationFailed'
        ? t('Volume registration failed')
        : condition.reason === 'VolumeRegistrationPending'
          ? t('Registering volumes…')
          : t('Volume registration pending');

  return <EmptyState titleText={title} headingLevel="h3" />;
};

export default VmStorageEmptyState;
