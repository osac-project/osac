import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import type { StatusKind } from '@osac/ui-components/components/Resource/ResourceStatusLabel';

/**
 * The severity corner of the platform status vocabulary: the four status kinds
 * whose palette entry carries the matching icon status, so they double as
 * PatternFly icon variants (drawer rows, modal headers).
 */
export type SeverityStatus = Extract<StatusKind, 'danger' | 'warning' | 'info' | 'custom'>;

/**
 * One vocabulary for severity presentation: every severity maps to the status
 * kind the platform label renders, so the platform palette owns severity
 * colors everywhere. UNSPECIFIED reads as custom (grey), INFO as info (blue),
 * WARNING as warning (orange), CRITICAL as danger (red).
 */
export const severityStatus: Record<NotificationSeverity, SeverityStatus> = {
  [NotificationSeverity.UNSPECIFIED]: 'custom',
  [NotificationSeverity.INFO]: 'info',
  [NotificationSeverity.WARNING]: 'warning',
  [NotificationSeverity.CRITICAL]: 'danger',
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
