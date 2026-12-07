import { EmptyState } from '@patternfly/react-core';

import type { ComputeInstanceCondition } from '@osac/types';

import { useTranslation } from '../../../hooks/useTranslation';

interface VmStorageEmptyStateProps {
  condition?: ComputeInstanceCondition;
}

const VmStorageEmptyState = ({ condition }: VmStorageEmptyStateProps) => {
  const { t } = useTranslation();

  const title =
    condition?.reason === 'VolumeRegistrationPending'
      ? t('Registering volumes…')
      : condition?.reason === 'VolumeRegistrationFailed'
        ? t('Volume registration failed')
        : t('No volumes registered.');

  return <EmptyState titleText={title} headingLevel="h3" />;
};

export default VmStorageEmptyState;
