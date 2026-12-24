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

  // The step can be revisited from the nav after it was valid once. Never
  // call the composing helper — it throws — while the Applies to step is
  // invalid; show a prompt to fix it instead.
  const appliesToIsValid =
    values.mode === 'category'
      ? Boolean(values.category)
      : values.mode === 'resource'
        ? Boolean(values.resourceType && values.resourceId?.trim())
        : Boolean(values.advancedFilter?.trim());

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
        <DescriptionListTerm>{t('Applies to')}</DescriptionListTerm>
        <DescriptionListDescription>
          {appliesToIsValid ? (
            <Stack>
              <span>{subscriptionSummary(values, t)}</span>
              <ExpandableSection toggleText={t('Show the filter (CEL)')}>
                <code>{composeSubscriptionFilter(values)}</code>
              </ExpandableSection>
            </Stack>
          ) : (
            <span>
              {t(
                'This step is incomplete. Go back to Applies to and finish it to review the filter.',
              )}
            </span>
          )}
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
