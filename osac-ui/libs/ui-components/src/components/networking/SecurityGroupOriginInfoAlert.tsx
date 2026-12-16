import { Alert } from '@patternfly/react-core';

import type { NetworkingResourceOrigin } from './networking-resource-origin';
import { useTranslation } from '../../hooks/useTranslation';

interface SecurityGroupOriginInfoAlertProps {
  origin?: NetworkingResourceOrigin;
}

const SecurityGroupOriginInfoAlert = ({ origin }: SecurityGroupOriginInfoAlertProps) => {
  const { t } = useTranslation();

  if (origin === 'default') {
    return (
      <Alert variant="info" isInline title={t('Default security group')}>
        {t(
          'This security group is managed by the system as a tenant default. You can edit its rules, but it cannot be deleted.',
        )}
      </Alert>
    );
  }

  if (origin === 'auto') {
    return (
      <Alert variant="info" isInline title={t('Auto')}>
        {t(
          'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
        )}
      </Alert>
    );
  }

  return null;
};

export default SecurityGroupOriginInfoAlert;
