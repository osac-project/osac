import { Alert } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

const BillingProviderUnavailableAlert = () => {
  const { t } = useTranslation();

  return (
    <Alert variant="warning" isInline title={t('Billing provider unavailable')}>
      {t('The billing provider did not answer the last check. Account status may be out of date.')}
    </Alert>
  );
};

export default BillingProviderUnavailableAlert;
