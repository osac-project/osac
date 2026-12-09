import { Label, Tooltip } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

/**
 * Compact `System managed` label shown next to a virtual network name. The
 * tooltip says why the network exists, because it disables Delete.
 */
const SystemManagedBadge = () => {
  const { t } = useTranslation();

  return (
    <Tooltip
      content={t('This virtual network is automatically created and managed by the system.')}
    >
      <Label isCompact color="grey">
        {t('System managed')}
      </Label>
    </Tooltip>
  );
};

export default SystemManagedBadge;
