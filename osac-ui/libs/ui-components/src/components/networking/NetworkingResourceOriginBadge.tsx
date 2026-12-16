import { Label, Tooltip } from '@patternfly/react-core';

import type { NetworkingResourceOrigin } from './networking-resource-origin';
import { useTranslation } from '../../hooks/useTranslation';

interface NetworkingResourceOriginBadgeProps {
  origin: NetworkingResourceOrigin;
}

/**
 * Compact `Default`/`Auto` label shown next to a networking resource name. The
 * tooltip says why the resource exists, because both origins disable Delete.
 */
const NetworkingResourceOriginBadge = ({ origin }: NetworkingResourceOriginBadgeProps) => {
  const { t } = useTranslation();

  if (origin === 'default') {
    return (
      <Tooltip content={t('Created by OSAC as the tenant default.')}>
        <Label isCompact color="grey">
          {t('System managed')}
        </Label>
      </Tooltip>
    );
  }

  return (
    <Tooltip content={t('Created automatically by OSAC.')}>
      <Label isCompact color="grey">
        {t('Auto')}
      </Label>
    </Tooltip>
  );
};

export default NetworkingResourceOriginBadge;
