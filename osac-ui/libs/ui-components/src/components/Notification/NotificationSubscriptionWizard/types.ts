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
