import type { FormikErrors } from 'formik';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import { MAX_FILTER_LENGTH, filterSyntaxError, isValidWebhookUrl } from '../webhookUrl';
import type { SubscriptionWizardValues } from './types';

export const getSubscriptionWizardSchema = (t: TFunction) => {
  const matchRequirement = t('Select at least one severity or provide an advanced filter.');
  return Yup.object({
    name: resourceNameSchema(t),
    target: Yup.string()
      .required(t('Webhook URL is required'))
      .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
    kindEvent: Yup.boolean(),
    kindQuota: Yup.boolean(),
    kindMeter: Yup.boolean(),
    kindBilling: Yup.boolean(),
    severityInfo: Yup.boolean(),
    severityWarning: Yup.boolean(),
    severityCritical: Yup.boolean(),
    advancedFilter: Yup.string()
      .max(MAX_FILTER_LENGTH, ({ max }) => t('Filter must be at most {{max}} characters.', { max }))
      .test(
        'cel-syntax',
        t('Check the filter syntax. It must be a valid CEL expression.'),
        (value) => !value || !filterSyntaxError(value),
      ),
  }).test('match-requirement', matchRequirement, function (values) {
    const anyKind =
      values?.kindEvent || values?.kindQuota || values?.kindMeter || values?.kindBilling;
    const anySeverity = values?.severityInfo || values?.severityWarning || values?.severityCritical;
    if (anyKind || anySeverity || values?.advancedFilter?.trim()) {
      return true;
    }
    return this.createError({
      path: 'match',
      message: matchRequirement,
    });
  });
};

export const subscriptionStepHasErrors = (
  stepId: string,
  errors: FormikErrors<SubscriptionWizardValues> & { match?: string },
): boolean => {
  switch (stepId) {
    case 'general':
      return Boolean(errors.name || errors.target);
    case 'match':
      return Boolean(errors.match || errors.advancedFilter);
    default:
      return false;
  }
};
