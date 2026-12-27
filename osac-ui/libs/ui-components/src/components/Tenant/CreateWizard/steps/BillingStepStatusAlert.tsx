import { Alert } from '@patternfly/react-core';

import { useTranslation } from '../../../../hooks/useTranslation';

type BillingStepStatusMode = 'unavailable' | 'permission-denied' | 'status-error';

interface BillingStepStatusAlertProps {
  mode: BillingStepStatusMode;
  isEdit?: boolean;
}

const BillingStepStatusAlert = ({ mode, isEdit = false }: BillingStepStatusAlertProps) => {
  const { t } = useTranslation();
  const copy: Record<BillingStepStatusMode, { title: string; body: string }> = {
    unavailable: {
      title: t('Billing provider unavailable'),
      body: isEdit
        ? t(
            'The billing provider is unavailable. You can save without billing and set it up later.',
          )
        : t(
            'The billing provider is unavailable. You can register without billing and set it up later.',
          ),
    },
    'permission-denied': {
      title: t('Permission denied'),
      body: isEdit
        ? t('You do not have permission to check billing setup. You can save without billing.')
        : t(
            'You do not have permission to check billing setup. You can register without billing and set it up later.',
          ),
    },
    'status-error': {
      title: t('Billing setup could not be checked'),
      body: isEdit
        ? t('Billing setup could not be checked. You can save without billing.')
        : t(
            'Billing setup could not be checked. You can register without billing and set it up later.',
          ),
    },
  };

  return (
    <Alert variant="warning" isInline isLiveRegion title={copy[mode].title}>
      {copy[mode].body}
    </Alert>
  );
};

export default BillingStepStatusAlert;
