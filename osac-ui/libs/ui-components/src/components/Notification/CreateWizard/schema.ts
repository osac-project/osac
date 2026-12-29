import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import type { SubscriptionResourceType } from '@osac/ui-components/components/Notification/notifications';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import { MAX_FILTER_LENGTH, filterSyntaxError, isValidWebhookUrl } from '../webhookUrl';
import type { SubscriptionMode } from './types';

export const getSubscriptionWizardSchema = (t: TFunction) =>
  Yup.object({
    name: resourceNameSchema(t),
    target: Yup.string()
      .required(t('Webhook URL is required'))
      .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
    mode: Yup.mixed<SubscriptionMode>().oneOf(['category', 'resource', 'custom']).required(),
    category: Yup.mixed<SubscriptionResourceType>().when('mode', {
      is: 'category',
      then: (schema) => schema.required(t('Pick a category.')),
      otherwise: (schema) => schema.notRequired(),
    }),
    resourceType: Yup.mixed<SubscriptionResourceType>().when('mode', {
      is: 'resource',
      then: (schema) => schema.required(t('Pick a resource type.')),
      otherwise: (schema) => schema.notRequired(),
    }),
    resourceId: Yup.string().when('mode', {
      is: 'resource',
      then: (schema) => schema.trim().required(t('Enter the resource id.')),
      otherwise: (schema) => schema.notRequired(),
    }),
    severities: Yup.array(),
    advancedFilter: Yup.string().when('mode', {
      is: 'custom',
      then: (schema) =>
        schema
          .trim()
          .required(t('Enter a CEL expression.'))
          .max(MAX_FILTER_LENGTH, ({ max }) =>
            t('Filter must be at most {{max}} characters.', { max }),
          )
          .test(
            'cel-syntax',
            t('Check the filter syntax. It must be a valid CEL expression.'),
            (value) => !value || !filterSyntaxError(value),
          ),
      otherwise: (schema) => schema.notRequired(),
    }),
  });

/**
 * The step errors Yup produces against the flat runtime shape: the schema
 * keys every arm's fields together, so this is a flat record rather than the
 * values' union on `mode`.
 */
export type SubscriptionWizardErrors = Partial<
  Record<'name' | 'target' | 'category' | 'resourceType' | 'resourceId' | 'advancedFilter', string>
>;

export const subscriptionStepHasErrors = (
  stepId: string,
  errors: SubscriptionWizardErrors,
): boolean => {
  switch (stepId) {
    case 'general':
      return Boolean(errors.name || errors.target);
    case 'match':
      return Boolean(
        errors.category || errors.resourceType || errors.resourceId || errors.advancedFilter,
      );
    default:
      return false;
  }
};
