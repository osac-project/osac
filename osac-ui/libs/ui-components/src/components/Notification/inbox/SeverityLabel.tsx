import { NotificationSeverity } from '@osac/types';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { severityStatus, severityText } from './severity';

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
