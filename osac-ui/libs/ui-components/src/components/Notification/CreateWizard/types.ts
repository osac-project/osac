import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import type { SubscriptionResourceType } from '@osac/ui-components/components/Notification/notifications';

export type SubscriptionMode = 'category' | 'resource' | 'custom';

/** Form values; the schema guarantees the mode's own fields before submit. */
export interface CategorySubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'category';
  /** The matched flow; undefined until the user picks one. */
  category: SubscriptionResourceType | undefined;
  /** Selected severities; empty means every severity. */
  severities: NotificationSeverity[];
}

/** Form values; the schema guarantees the mode's own fields before submit. */
export interface ResourceSubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'resource';
  /** The object type; undefined until the user picks one. */
  resourceType: SubscriptionResourceType | undefined;
  /** The object id; empty until entered. */
  resourceId: string;
  /** Selected severities; empty means every severity. */
  severities: NotificationSeverity[];
}

/** Form values; the schema guarantees the mode's own fields before submit. */
export interface CustomSubscriptionWizardValues {
  name: string;
  target: string;
  mode: 'custom';
  /** The CEL expression; empty until entered. */
  advancedFilter: string;
}

/**
 * The wizard's form values: a discriminated union on `mode`, so each match
 * mode carries exactly its own fields and reading another mode's field fails
 * the build.
 */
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

export interface SubscriptionResourceTypeMeta {
  /** Category-mode label: the whole flow, plural. */
  categoryLabel: (t: TFunction) => string;
  /** Resource-mode label: one object, singular. */
  typeLabel: (t: TFunction) => string;
}

/**
 * One map of the flows a subscription can match, keyed by the `spec.object`
 * oneof arm that carries them. Every category or resource label in the wizard
 * derives from this map; nothing restates it.
 */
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

/** Select options for the category mode, derived from the one map. */
export const subscriptionCategoryOptions = (
  t: TFunction,
): { value: SubscriptionResourceType; label: string }[] =>
  (Object.keys(SUBSCRIPTION_RESOURCE_TYPES) as SubscriptionResourceType[]).map((type) => ({
    value: type,
    label: SUBSCRIPTION_RESOURCE_TYPES[type].categoryLabel(t),
  }));

/** Select options for the resource mode, derived from the one map. */
export const subscriptionResourceTypeOptions = (
  t: TFunction,
): { value: SubscriptionResourceType; label: string }[] =>
  (Object.keys(SUBSCRIPTION_RESOURCE_TYPES) as SubscriptionResourceType[]).map((type) => ({
    value: type,
    label: SUBSCRIPTION_RESOURCE_TYPES[type].typeLabel(t),
  }));
