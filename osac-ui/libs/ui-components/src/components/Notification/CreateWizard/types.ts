import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import type { SubscriptionResourceType } from '@osac/ui-components/components/Notification/notifications';

export type SubscriptionMode = 'category' | 'resource' | 'custom';

export interface CategorySubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'category';
  category: SubscriptionResourceType | undefined;
  severities: NotificationSeverity[];
}

export interface ResourceSubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'resource';
  resourceType: SubscriptionResourceType | undefined;
  resourceId: string;
  severities: NotificationSeverity[];
}

export interface CustomSubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'custom';
  advancedFilter: string;
}

/** The wizard's form values: a discriminated union on `mode`. */
export type SubscriptionWizardValues =
  | CategorySubscriptionWizardValues
  | ResourceSubscriptionWizardValues
  | CustomSubscriptionWizardValues;

export const INITIAL_VALUES: SubscriptionWizardValues = {
  name: '',
  target: '',
  mode: 'category',
  category: undefined,
  severities: [],
};

interface SubscriptionResourceTypeMeta {
  categoryLabel: (t: TFunction) => string;
  typeLabel: (t: TFunction) => string;
}

/** The flows a subscription can match, keyed by the spec.object oneof arm. */
export const SUBSCRIPTION_RESOURCE_TYPES: Record<
  SubscriptionResourceType,
  SubscriptionResourceTypeMeta
> = {
  computeInstance: {
    categoryLabel: (t) => t('Virtual machines'),
    typeLabel: (t) => t('Virtual machine'),
  },
  bareMetalInstance: {
    categoryLabel: (t) => t('Bare metal instances'),
    typeLabel: (t) => t('Bare metal instance'),
  },
  cluster: {
    categoryLabel: (t) => t('Clusters'),
    typeLabel: (t) => t('Cluster'),
  },
};

export const subscriptionCategoryOptions = (
  t: TFunction,
): { value: SubscriptionResourceType; label: string }[] =>
  (Object.keys(SUBSCRIPTION_RESOURCE_TYPES) as SubscriptionResourceType[]).map((type) => ({
    value: type,
    label: SUBSCRIPTION_RESOURCE_TYPES[type].categoryLabel(t),
  }));

export const subscriptionResourceTypeOptions = (
  t: TFunction,
): { value: SubscriptionResourceType; label: string }[] =>
  (Object.keys(SUBSCRIPTION_RESOURCE_TYPES) as SubscriptionResourceType[]).map((type) => ({
    value: type,
    label: SUBSCRIPTION_RESOURCE_TYPES[type].typeLabel(t),
  }));
