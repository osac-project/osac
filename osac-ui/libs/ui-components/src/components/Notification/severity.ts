import { NotificationSeverity } from '@osac/types';

/**
 * Shared presentation for notification severities. Plain data, not a component;
 * labelKey is a literal English string suitable for useTranslation.
 * UNSPECIFIED maps to info/blue because SeverityPresentation has no grey.
 */
export type SeverityPresentation = {
  labelKey: string;
  color: 'blue' | 'orange' | 'red';
  iconStatus: 'info' | 'warning' | 'danger';
};

export const severityPresentation: Record<NotificationSeverity, SeverityPresentation> = {
  [NotificationSeverity.UNSPECIFIED]: {
    labelKey: 'Unspecified',
    color: 'blue',
    iconStatus: 'info',
  },
  [NotificationSeverity.INFO]: { labelKey: 'Info', color: 'blue', iconStatus: 'info' },
  [NotificationSeverity.WARNING]: { labelKey: 'Warning', color: 'orange', iconStatus: 'warning' },
  [NotificationSeverity.CRITICAL]: { labelKey: 'Critical', color: 'red', iconStatus: 'danger' },
};

export const SEVERITY_ORDER: readonly NotificationSeverity[] = [
  NotificationSeverity.CRITICAL,
  NotificationSeverity.WARNING,
  NotificationSeverity.INFO,
];
