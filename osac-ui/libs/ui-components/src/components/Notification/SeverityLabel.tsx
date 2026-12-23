import type { ComponentType, SVGProps } from 'react';
import ExclamationCircleIcon from '@patternfly/react-icons/dist/esm/icons/exclamation-circle-icon';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';
import WarningTriangleIcon from '@patternfly/react-icons/dist/esm/icons/warning-triangle-icon';

import { NotificationSeverity } from '@osac/types';
import {
  ResourceStatusLabel,
  type StatusKind,
} from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { severityPresentation, severityText } from './severity';

const SEVERITY_ICON: Record<NotificationSeverity, ComponentType<SVGProps<SVGSVGElement>>> = {
  [NotificationSeverity.UNSPECIFIED]: InfoCircleIcon,
  [NotificationSeverity.INFO]: InfoCircleIcon,
  [NotificationSeverity.WARNING]: WarningTriangleIcon,
  [NotificationSeverity.CRITICAL]: ExclamationCircleIcon,
};

const SEVERITY_STATUS: Record<NotificationSeverity, StatusKind> = {
  [NotificationSeverity.UNSPECIFIED]: 'unspecified',
  [NotificationSeverity.INFO]: 'progressing',
  [NotificationSeverity.WARNING]: 'progressing',
  [NotificationSeverity.CRITICAL]: 'failed',
};

interface SeverityLabelProps {
  severity?: NotificationSeverity;
}

/** Icon + compact status Label severity cell shared by the inbox. */
const SeverityLabel = ({ severity }: SeverityLabelProps) => {
  const { t } = useTranslation();
  const s = severity ?? NotificationSeverity.UNSPECIFIED;
  const presentation = severityPresentation[s];

  return (
    <ResourceStatusLabel
      status={SEVERITY_STATUS[s]}
      color={presentation.color}
      iconStatus={presentation.iconStatus}
      icon={SEVERITY_ICON[s]}
      noIcon={false}
      text={severityText(s, t)}
      isCompact
    />
  );
};

export default SeverityLabel;
