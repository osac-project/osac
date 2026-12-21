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
    severityInfo: Yup.boolean().required(),
    severityWarning: Yup.boolean().required(),
    severityCritical: Yup.boolean().required(),
    advancedFilter: Yup.string()
      .default('')
      .max(MAX_FILTER_LENGTH, ({ max }) => t('Filter must be at most {{max}} characters.', { max }))
      .test(
        'cel-syntax',
        t('Check the filter syntax. It must be a valid CEL expression.'),
        (value) => !value || !filterSyntaxError(value),
      ),
  }).test('match-requirement', matchRequirement, function (values) {
    const anySeverity = values?.severityInfo || values?.severityWarning || values?.severityCritical;
    if (anySeverity || values?.advancedFilter) {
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
    case 'details':
      return Boolean(errors.name || errors.target);
    case 'match':
      return Boolean(errors.match || errors.advancedFilter);
    default:
      return false;
  }
};
