import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  ExpandableSection,
  Stack,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { SubscriptionWizardValues } from './types';
import { composeSubscriptionFilter, subscriptionSummary } from './utils';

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
        <DescriptionListDescription>
          <Stack>
            <span>{subscriptionSummary(values, t)}</span>
            <ExpandableSection toggleText={t('Show the filter (CEL)')}>
              <code>{composeSubscriptionFilter(values)}</code>
            </ExpandableSection>
          </Stack>
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Scope')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Entire tenant')}</DescriptionListDescription>
      </DescriptionListGroup>
    </DescriptionList>
  );
};

export default ReviewStep;
