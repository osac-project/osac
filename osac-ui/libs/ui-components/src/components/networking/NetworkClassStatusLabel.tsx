import type { TFunction } from 'i18next';

import { NetworkClassState } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';
import { ResourceStatusLabel, type StatusLabelProps } from '../Resource/ResourceStatusLabel';

interface NetworkClassStatusLabelProps {
  state?: NetworkClassState;
}

const networkClassStatusMap = (t: TFunction): Record<NetworkClassState, StatusLabelProps> => ({
  [NetworkClassState.UNSPECIFIED]: {
    status: 'unspecified',
    text: t('Unknown'),
  },
  [NetworkClassState.PENDING]: {
    status: 'progressing',
    text: t('Pending'),
  },
  [NetworkClassState.READY]: {
    status: 'ready',
    text: t('Ready'),
  },
  [NetworkClassState.FAILED]: {
    status: 'failed',
    text: t('Failed'),
  },
});

const NetworkClassStatusLabel = ({ state }: NetworkClassStatusLabelProps) => {
  const { t } = useTranslation();

  const statusMap = networkClassStatusMap(t);
  const status =
    state !== undefined && state in statusMap
      ? statusMap[state]
      : statusMap[NetworkClassState.UNSPECIFIED];

  return <ResourceStatusLabel {...status} />;
};

export default NetworkClassStatusLabel;
