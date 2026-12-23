export interface SubscriptionWizardValues {
  name: string;
  target: string;
  kindEvent: boolean;
  kindQuota: boolean;
  kindMeter: boolean;
  kindBilling: boolean;
  severityInfo: boolean;
  severityWarning: boolean;
  severityCritical: boolean;
  advancedFilter: string;
}

export const INITIAL_VALUES: SubscriptionWizardValues = {
  name: '',
  target: '',
  kindEvent: false,
  kindQuota: false,
  kindMeter: false,
  kindBilling: false,
  severityInfo: false,
  severityWarning: false,
  severityCritical: false,
  advancedFilter: '',
};
