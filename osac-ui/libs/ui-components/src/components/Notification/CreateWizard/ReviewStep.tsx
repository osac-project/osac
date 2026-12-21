import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { SubscriptionWizardValues } from './types';
import { matchSummary } from './utils';

const ReviewStep = () => {
  const { t } = useTranslation();
  const { values } = useFormikContext<SubscriptionWizardValues>();

  return (
    <DescriptionList isCompact aria-label={t('Review')}>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
        <DescriptionListDescription>{values.name}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Channel')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Webhook')}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Webhook URL')}</DescriptionListTerm>
        <DescriptionListDescription>{values.target}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Match')}</DescriptionListTerm>
        <DescriptionListDescription>{matchSummary(values, t)}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Scope')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Entire tenant')}</DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

export default ReviewStep;
