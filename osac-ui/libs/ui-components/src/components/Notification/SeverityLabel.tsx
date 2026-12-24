import type { ComponentType, SVGProps } from 'react';
import { Label } from '@patternfly/react-core';
import ExclamationCircleIcon from '@patternfly/react-icons/dist/esm/icons/exclamation-circle-icon';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';
import WarningTriangleIcon from '@patternfly/react-icons/dist/esm/icons/warning-triangle-icon';

import { NotificationSeverity } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { severityPresentation, severityText } from './severity';

const SEVERITY_ICON: Record<NotificationSeverity, ComponentType<SVGProps<SVGSVGElement>>> = {
  [NotificationSeverity.UNSPECIFIED]: InfoCircleIcon,
  [NotificationSeverity.INFO]: InfoCircleIcon,
  [NotificationSeverity.WARNING]: WarningTriangleIcon,
  [NotificationSeverity.CRITICAL]: ExclamationCircleIcon,
};

interface SeverityLabelProps {
  severity?: NotificationSeverity;
}

/** Icon + Label severity cell shared by the inbox; color follows the raw palette. */
const SeverityLabel = ({ severity }: SeverityLabelProps) => {
  const { t } = useTranslation();
  const s = severity ?? NotificationSeverity.UNSPECIFIED;
  const SeverityIcon = SEVERITY_ICON[s];

  return (
    <Label color={severityPresentation[s].color} icon={<SeverityIcon aria-hidden />} isCompact>
      {severityText(s, t)}
    </Label>
  );
};

export default SeverityLabel;
