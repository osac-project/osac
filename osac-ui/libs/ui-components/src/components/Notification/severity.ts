import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';

/**
 * Shared presentation for notification severities. Plain data, not a component;
 * the components render text via severityText() so every string goes through t().
 * The label uses the raw PatternFly v6 Label color palette, matching the project
 * convention in ResourceStatusLabel; the icon status token keeps the semantic
 * icon colors of the drawer.
 */
type SeverityPresentation = {
  color: 'grey' | 'blue' | 'orange' | 'red';
  iconStatus: 'info' | 'warning' | 'danger';
};

export const severityPresentation: Record<NotificationSeverity, SeverityPresentation> = {
  [NotificationSeverity.UNSPECIFIED]: { color: 'grey', iconStatus: 'info' },
  [NotificationSeverity.INFO]: { color: 'blue', iconStatus: 'info' },
  [NotificationSeverity.WARNING]: { color: 'orange', iconStatus: 'warning' },
  [NotificationSeverity.CRITICAL]: { color: 'red', iconStatus: 'danger' },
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
