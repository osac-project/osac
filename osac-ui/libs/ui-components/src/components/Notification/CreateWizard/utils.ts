import type { TFunction } from 'i18next';

import { NotificationKind, NotificationSeverity } from '@osac/types';
import {
  kindInFilter,
  severityInFilter,
} from '@osac/ui-components/components/Notification/notifications';

import type { SubscriptionWizardValues } from './types';

type SelectableSeverity =
  | NotificationSeverity.INFO
  | NotificationSeverity.WARNING
  | NotificationSeverity.CRITICAL;

export type SelectableKind =
  | NotificationKind.EVENT
  | NotificationKind.QUOTA
  | NotificationKind.METER
  | NotificationKind.BILLING;

export const selectedKinds = (values: SubscriptionWizardValues): SelectableKind[] => {
  const kinds: SelectableKind[] = [];
  if (values.kindEvent) {
    kinds.push(NotificationKind.EVENT);
  }
  if (values.kindQuota) {
    kinds.push(NotificationKind.QUOTA);
  }
  if (values.kindMeter) {
    kinds.push(NotificationKind.METER);
  }
  if (values.kindBilling) {
    kinds.push(NotificationKind.BILLING);
  }
  return kinds;
};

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
 * requires at least one event kind, one severity, or an advanced filter, so
 * reaching this with none is a bug in the wizard, not a state to paper over.
 */
export const composeSubscriptionFilter = (values: SubscriptionWizardValues): string => {
  const advanced = values.advancedFilter?.trim();
  if (advanced) {
    return advanced;
  }
  const kinds = selectedKinds(values);
  const severities = selectedSeverities(values);
  if (kinds.length === 0 && severities.length === 0) {
    throw new Error(
      'composeSubscriptionFilter called with no event kinds, no severities, and no advanced filter',
    );
  }
  if (kinds.length === 0) {
    return severityInFilter(severities);
  }
  if (severities.length === 0) {
    return kindInFilter(kinds);
  }
  return `${kindInFilter(kinds)} && ${severityInFilter(severities)}`;
};

export const matchSummary = (values: SubscriptionWizardValues, t: TFunction): string => {
  const advanced = values.advancedFilter?.trim();
  if (advanced) {
    return advanced;
  }
  const kindLabels: Record<SelectableKind, string> = {
    [NotificationKind.EVENT]: t('Event'),
    [NotificationKind.QUOTA]: t('Quota'),
    [NotificationKind.METER]: t('Meter'),
    [NotificationKind.BILLING]: t('Billing'),
  };
  const severityLabels: Record<SelectableSeverity, string> = {
    [NotificationSeverity.INFO]: t('Info'),
    [NotificationSeverity.WARNING]: t('Warning'),
    [NotificationSeverity.CRITICAL]: t('Critical'),
  };
  const kinds = selectedKinds(values).map((kind) => kindLabels[kind]);
  const severities = selectedSeverities(values).map((severity) => severityLabels[severity]);
  return [...kinds, ...severities].join(', ');
};
