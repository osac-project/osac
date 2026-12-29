import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import type { StatusKind } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

/** The four status kinds whose palette carries the matching severity color. */
type SeverityStatus = Extract<StatusKind, 'danger' | 'warning' | 'info' | 'custom'>;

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

/** Every severity except UNSPECIFIED, in enum order. */
export const selectableSeverities: readonly NotificationSeverity[] = [
  NotificationSeverity.INFO,
  NotificationSeverity.WARNING,
  NotificationSeverity.CRITICAL,
];

interface SeverityLabelProps {
  severity?: NotificationSeverity;
}

/** Severity cell shared by every notification surface; the platform palette owns the color. */
const SeverityLabel = ({ severity }: SeverityLabelProps) => {
  const { t } = useTranslation();
  const s = severity ?? NotificationSeverity.UNSPECIFIED;

  return <ResourceStatusLabel status={severityStatus[s]} text={severityText(s, t)} />;
};

export default SeverityLabel;
