import { Label, Tooltip } from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import {
  AUTO_NETWORKING_KIND_LABEL,
  AUTO_NETWORKING_RESOURCE_LABEL,
  type NetworkingResourceOrigin,
} from './networking-resource-origin';
import { useTranslation } from '../../hooks/useTranslation';

interface NetworkingResourceOriginBadgeProps {
  origin: NetworkingResourceOrigin;
  labels?: Record<string, string>;
}

const autoCreatedKind = (kind: string | undefined, t: TFunction): string | undefined => {
  switch (kind) {
    case 'compute_instance':
      return t('virtual machine');
    case 'baremetal_instance':
      return t('bare metal instance');
    case 'cluster':
      return t('cluster');
    default:
      return undefined;
  }
};

const autoCreatedDescription = (
  labels: Record<string, string> | undefined,
  t: TFunction,
): string => {
  const owner = labels?.[AUTO_NETWORKING_RESOURCE_LABEL];
  const kind = autoCreatedKind(labels?.[AUTO_NETWORKING_KIND_LABEL], t);
  return owner && kind
    ? t('Created automatically for {{kind}} {{owner}}. It is deleted with it.', { kind, owner })
    : t('Created automatically.');
};

/**
 * Compact gray `Default`/`Auto` label shown next to a networking resource name.
 * The tooltip says why the resource exists, because both origins disable Delete.
 */
const NetworkingResourceOriginBadge = ({ origin, labels }: NetworkingResourceOriginBadgeProps) => {
  const { t } = useTranslation();
  const description =
    origin === 'default'
      ? t('Created automatically as a tenant default.')
      : autoCreatedDescription(labels, t);

  return (
    <Tooltip content={description}>
      <Label color="grey" variant="filled" isCompact>
        {origin === 'default' ? t('System managed') : t('Auto')}
      </Label>
    </Tooltip>
  );
};

export default NetworkingResourceOriginBadge;
