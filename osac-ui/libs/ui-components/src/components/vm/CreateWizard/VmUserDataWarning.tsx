import { Alert, AlertGroup } from '@patternfly/react-core';

import { useTranslation } from '../../../hooks/useTranslation';

interface Props {
  isSecretCleared: boolean;
}

const VmUserDataWarning = ({ isSecretCleared }: Props) => {
  const { t } = useTranslation();

  return (
    <AlertGroup isLiveRegion>
      {isSecretCleared && (
        <Alert variant="warning" isInline title={t('User-data secret cleared')}>
          {t(
            'The selected user-data secret is incompatible with the guest OS family and was cleared. Select a secret or provide inline user data.',
          )}
        </Alert>
      )}
    </AlertGroup>
  );
};

export default VmUserDataWarning;
