import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';

/**
 * Shared presentation for notification severities. Plain data, not a component;
 * the components render text via severityText() so every string goes through t().
 * The status token is the PatternFly v6 Label status, matching the drawer icons.
 */
type SeverityPresentation = {
  status: 'info' | 'warning' | 'danger';
  iconStatus: 'info' | 'warning' | 'danger';
};

export const severityPresentation: Record<NotificationSeverity, SeverityPresentation> = {
  [NotificationSeverity.UNSPECIFIED]: { status: 'info', iconStatus: 'info' },
  [NotificationSeverity.INFO]: { status: 'info', iconStatus: 'info' },
  [NotificationSeverity.WARNING]: { status: 'warning', iconStatus: 'warning' },
  [NotificationSeverity.CRITICAL]: { status: 'danger', iconStatus: 'danger' },
};

export const severityText = (severity: NotificationSeverity, t: TFunction): string => {
  const labels: Record<NotificationSeverity, string> = {
    [NotificationSeverity.UNSPECIFIED]: t('Unspecified'),
    [NotificationSeverity.INFO]: t('Info'),
    [NotificationSeverity.WARNING]: t('Warning'),
    [NotificationSeverity.CRITICAL]: t('Critical'),
  };
  return labels[severity];
};
