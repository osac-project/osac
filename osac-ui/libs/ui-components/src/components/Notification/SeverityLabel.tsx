import type { ComponentType, SVGProps } from 'react';
import { Flex, Icon, Label } from '@patternfly/react-core';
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

/** Icon + compact Label severity cell shared by the inbox. */
const SeverityLabel = ({ severity }: SeverityLabelProps) => {
  const { t } = useTranslation();
  const presentation = severityPresentation[severity ?? NotificationSeverity.UNSPECIFIED];
  const SeverityIcon = SEVERITY_ICON[severity ?? NotificationSeverity.UNSPECIFIED];

  return (
    <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
      <Icon status={presentation.iconStatus} isInline>
        <SeverityIcon aria-hidden />
      </Icon>
      <Label color={presentation.color} isCompact>
        {severityText(severity ?? NotificationSeverity.UNSPECIFIED, t)}
      </Label>
    </Flex>
  );
};

export default SeverityLabel;
