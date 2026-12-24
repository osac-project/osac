import type { VolumeSpec } from '@osac/types';

import { getVolumeOwnerDisplay } from './utils';
import { useTranslation } from '../../hooks/useTranslation';
import { InstanceTypeIcon } from '../InstanceCard/InstanceCard';
import ResourceLink from '../Resource/ResourceLink';

const ownerTargets = {
  computeInstance: { icon: 'vm', basePath: '/vms' },
  cluster: { icon: 'cluster', basePath: '/clusters' },
} as const;

const VolumeOwnerValue = ({ owner }: { owner?: VolumeSpec['owner'] }) => {
  const { t } = useTranslation();
  const display = getVolumeOwnerDisplay(owner, t);
  if (!display) {
    return '—';
  }

  const { icon, basePath } = ownerTargets[display.kind];
  return (
    <>
      <span className="pf-v6-u-mr-xs" role="img" aria-label={display.type}>
        <InstanceTypeIcon kind={icon} />
      </span>
      {display.id ? (
        <ResourceLink basePath={basePath} id={display.id} name={display.name} />
      ) : (
        display.name || '—'
      )}
    </>
  );
};

export default VolumeOwnerValue;
