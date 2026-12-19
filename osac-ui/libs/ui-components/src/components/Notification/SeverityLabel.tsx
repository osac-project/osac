import { Flex, Icon, Label } from '@patternfly/react-core';

import { NotificationSeverity } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { severityPresentation, severityText } from './severity';
import { SEVERITY_ICON } from './severityIcon';

interface SeverityLabelProps {
  severity?: NotificationSeverity;
}

/** Icon + compact Label severity cell shared by the inbox and broadcast list pages. */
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
