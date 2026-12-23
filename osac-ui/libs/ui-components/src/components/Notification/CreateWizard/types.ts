export type SubscriptionMode = 'category' | 'resource' | 'custom';

/** A resource flow: all objects of the type are matched. */
export type SubscriptionCategory = 'vmaas' | 'bmaas' | 'caas';

/** The object types the subscription filter can address by id. */
export type SubscriptionResourceType = 'compute_instance' | 'bare_metal_instance' | 'cluster';

export interface SubscriptionWizardValues {
  name: string;
  target: string;
  mode: SubscriptionMode;
  category?: SubscriptionCategory;
  resourceType?: SubscriptionResourceType;
  resourceId?: string;
  severityInfo: boolean;
  severityWarning: boolean;
  severityCritical: boolean;
  advancedFilter?: string;
}

export const INITIAL_VALUES: SubscriptionWizardValues = {
  name: '',
  target: '',
  mode: 'category',
  severityInfo: false,
  severityWarning: false,
  severityCritical: false,
};
