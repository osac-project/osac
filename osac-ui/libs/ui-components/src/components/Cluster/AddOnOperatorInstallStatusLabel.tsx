import type { TFunction } from 'i18next';

import { AddOnOperatorInstallState } from '@osac/types';
import {
  ResourceStatusLabel,
  type StatusKind,
} from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const operatorStateLabel = (state: AddOnOperatorInstallState, t: TFunction): string => {
  switch (state) {
    case AddOnOperatorInstallState.PENDING:
      return t('Pending');
    case AddOnOperatorInstallState.INSTALLING:
      return t('Installing');
    case AddOnOperatorInstallState.INSTALLED:
      return t('Installed');
    case AddOnOperatorInstallState.FAILED:
      return t('Failed');
    default:
      return t('Unknown');
  }
};

const statusKind = (state: AddOnOperatorInstallState): StatusKind => {
  switch (state) {
    case AddOnOperatorInstallState.INSTALLED:
      return 'ready';
    case AddOnOperatorInstallState.FAILED:
      return 'failed';
    case AddOnOperatorInstallState.INSTALLING:
    case AddOnOperatorInstallState.PENDING:
      return 'progressing';
    default:
      return 'unspecified';
  }
};

interface AddOnOperatorInstallStatusLabelProps {
  state: AddOnOperatorInstallState;
  count?: number;
}

const AddOnOperatorInstallStatusLabel = ({
  state,
  count,
}: AddOnOperatorInstallStatusLabelProps) => {
  const { t } = useTranslation();
  const status = operatorStateLabel(state, t);
  return (
    <ResourceStatusLabel
      status={statusKind(state)}
      text={
        count === undefined
          ? status
          : t('{{clusterCount}} {{status}}', { clusterCount: count, status })
      }
    />
  );
};

export default AddOnOperatorInstallStatusLabel;
