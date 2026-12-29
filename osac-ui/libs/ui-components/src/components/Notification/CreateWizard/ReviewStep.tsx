import {
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  ExpandableSection,
  Stack,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { composeSubscriptionFilter } from '@osac/ui-components/components/Notification/notifications';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { subscriptionStepHasErrors } from './schema';
import type { SubscriptionWizardValues } from './types';
import { subscriptionMatchFromValues, subscriptionSummary } from './utils';

const ReviewStep = () => {
  const { t } = useTranslation();
  const { values, errors } = useFormikContext<SubscriptionWizardValues>();

  // The schema owns validity: the match step's errors say whether the summary
  // can render. Formik re-validates on every change and the footer on every
  // Next, so a step reached from the nav never shows stale errors.
  const matchHasErrors = subscriptionStepHasErrors('match', errors);
  const match = matchHasErrors ? undefined : subscriptionMatchFromValues(values);

  return (
    <DescriptionList isCompact aria-label={t('Review')}>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Name')}</DescriptionListTerm>
        <DescriptionListDescription>
          <TruncatedText content={values.name} maxCharsDisplayed={48} />
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Channel')}</DescriptionListTerm>
        <DescriptionListDescription>{t('Webhook')}</DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Webhook URL')}</DescriptionListTerm>
        <DescriptionListDescription>
          <TruncatedText content={values.target} maxCharsDisplayed={64} />
        </DescriptionListDescription>
      </DescriptionListGroup>
      <DescriptionListGroup>
        <DescriptionListTerm>{t('Applies to')}</DescriptionListTerm>
        <DescriptionListDescription>
          {match ? (
            <Stack>
              <span>{subscriptionSummary(match, t)}</span>
              <ExpandableSection toggleText={t('Show the filter (CEL)')}>
                <code>
                  <TruncatedText
                    content={composeSubscriptionFilter(match)}
                    maxCharsDisplayed={96}
                  />
                </code>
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
