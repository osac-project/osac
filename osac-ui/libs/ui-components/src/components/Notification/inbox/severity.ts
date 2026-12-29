import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import type { StatusKind } from '@osac/ui-components/components/Resource/ResourceStatusLabel';

/** The four status kinds whose palette carries the matching severity color. */
export type SeverityStatus = Extract<StatusKind, 'danger' | 'warning' | 'info' | 'custom'>;

/** Every severity maps to its status kind; the palette owns the colors. */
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
