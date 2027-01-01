import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import type { ResourceSelectValue } from '@osac/ui-components/components/Form/ResourceSelectField';
import type { SubscriptionResourceType } from '@osac/ui-components/components/Notification/notifications';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

import { MAX_FILTER_LENGTH, isValidWebhookUrl } from '../webhookUrl';
import type { SubscriptionMode } from './types';

export const getSubscriptionWizardSchema = (t: TFunction) =>
  Yup.object({
    name: resourceNameSchema(t),
    target: Yup.string()
      .required(t('Webhook URL is required'))
      .test('https-url', t('Enter a valid https URL.'), isValidWebhookUrl),
    mode: Yup.mixed<SubscriptionMode>().required(),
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
    resource: Yup.mixed<ResourceSelectValue>().when('mode', {
      is: 'resource',
      then: (schema) =>
        schema.test('resource-selected', t('Pick a resource.'), (value) =>
          Boolean(value && value.id),
        ),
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
          ),
      otherwise: (schema) => schema.notRequired(),
    }),
  });

type SubscriptionWizardErrors = Partial<
  Record<'name' | 'target' | 'category' | 'resourceType' | 'advancedFilter', string>
> & {
  resource?: unknown;
};

export const subscriptionStepHasErrors = (
  stepId: string,
  errors: SubscriptionWizardErrors,
): boolean => {
  switch (stepId) {
    case 'general':
      return Boolean(errors.name || errors.target);
    case 'match':
      return Boolean(
        errors.category || errors.resourceType || errors.resource || errors.advancedFilter,
      );
    default:
      return false;
  }
};
