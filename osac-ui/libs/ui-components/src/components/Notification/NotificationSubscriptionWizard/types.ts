export interface SubscriptionWizardValues {
  name: string;
  target: string;
  severityInfo: boolean;
  severityWarning: boolean;
  severityCritical: boolean;
  advancedFilter: string;
}

export const INITIAL_VALUES: SubscriptionWizardValues = {
  name: '',
  target: '',
  severityInfo: false,
  severityWarning: false,
  severityCritical: false,
  advancedFilter: '',
};

/** Server-side cap on the subscription filter (see private_notification_subscriptions_server.go). */
export const MAX_FILTER_LENGTH = 2048;
