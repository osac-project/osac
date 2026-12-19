import type { FormikErrors } from 'formik';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import { isValidWebhookUrl } from '../webhookUrl';
import { MAX_FILTER_LENGTH, type SubscriptionWizardValues } from './types';

export const getSubscriptionWizardSchema = (t: TFunction) =>
  Yup.object({
    name: resourceNameSchema(t),
    target: Yup.string()
      .required(t('Webhook URL is required'))
      .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
    severityInfo: Yup.boolean().required(),
    severityWarning: Yup.boolean().required(),
    severityCritical: Yup.boolean().required(),
    advancedFilter: Yup.string()
      .default('')
      .max(MAX_FILTER_LENGTH, ({ max }) =>
        t('Filter must be at most {{max}} characters.', { max }),
      ),
  }).test(
    'match-requirement',
    t('Select at least one severity or provide an advanced filter.'),
    function (values) {
      const anySeverity =
        values?.severityInfo || values?.severityWarning || values?.severityCritical;
      if (anySeverity || values?.advancedFilter) {
        return true;
      }
      return this.createError({
        path: 'match',
        message: t('Select at least one severity or provide an advanced filter.'),
      });
    },
  );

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
