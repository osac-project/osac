import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import { severityInFilter } from '@osac/ui-components/components/Notification/notifications';

import type { SubscriptionWizardValues } from './types';


export type SelectableSeverity =
  | NotificationSeverity.INFO
  | NotificationSeverity.WARNING
  | NotificationSeverity.CRITICAL;

export const selectedSeverities = (values: SubscriptionWizardValues): SelectableSeverity[] => {
  const severities: SelectableSeverity[] = [];
  if (values.severityInfo) {
    severities.push(NotificationSeverity.INFO);
  }
  if (values.severityWarning) {
    severities.push(NotificationSeverity.WARNING);
  }
  if (values.severityCritical) {
    severities.push(NotificationSeverity.CRITICAL);
  }
  return severities;
};

/**
 * Composes the filter the server stores on the subscription. The Match step
 * requires at least one severity or an advanced filter, so reaching neither is
 * a bug in the wizard, not a state to paper over.
 */
export const composeSubscriptionFilter = (values: SubscriptionWizardValues): string => {
  if (values.advancedFilter) {
    return values.advancedFilter;
  }
  const selected = selectedSeverities(values);
  if (selected.length === 0) {
    throw new Error('composeSubscriptionFilter called with no severities and no advanced filter');
  }
  return severityInFilter(selected);
};

export const matchSummary = (values: SubscriptionWizardValues, t: TFunction): string => {
  if (values.advancedFilter) {
    return values.advancedFilter;
  }
  const selected = selectedSeverities(values);
  const labels: Record<SelectableSeverity, string> = {
    [NotificationSeverity.INFO]: t('Info'),
    [NotificationSeverity.WARNING]: t('Warning'),
    [NotificationSeverity.CRITICAL]: t('Critical'),
  };
  return selected.map((severity) => labels[severity]).join(', ');
};
