import type { ComponentType, SVGProps } from 'react';
import ExclamationCircleIcon from '@patternfly/react-icons/dist/esm/icons/exclamation-circle-icon';
import InfoCircleIcon from '@patternfly/react-icons/dist/esm/icons/info-circle-icon';
import WarningTriangleIcon from '@patternfly/react-icons/dist/esm/icons/warning-triangle-icon';

import { NotificationSeverity } from '@osac/types';

export const SEVERITY_ICON: Record<NotificationSeverity, ComponentType<SVGProps<SVGSVGElement>>> = {
  [NotificationSeverity.UNSPECIFIED]: InfoCircleIcon,
  [NotificationSeverity.INFO]: InfoCircleIcon,
  [NotificationSeverity.WARNING]: WarningTriangleIcon,
  [NotificationSeverity.CRITICAL]: ExclamationCircleIcon,
};
