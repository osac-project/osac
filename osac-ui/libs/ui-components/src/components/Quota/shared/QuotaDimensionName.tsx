import { Content, Stack, StackItem } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { describeQuotaDimension, quotaDomainLabel } from '../utils/quotaDimensions';

interface QuotaDimensionNameProps {
  dimension: string;
  secondary?: 'id' | 'domain';
}

/** The dimension label with its id or service area underneath, shared by every quota table. */
const QuotaDimensionName = ({ dimension, secondary = 'domain' }: QuotaDimensionNameProps) => {
  const { t } = useTranslation();
  const info = describeQuotaDimension(dimension);
  return (
    <Stack>
      <StackItem>
        <Content component="p">{info.label}</Content>
      </StackItem>
      <StackItem>
        <Content component="small">
          {secondary === 'id' ? info.id : quotaDomainLabel(t, info.domain)}
        </Content>
      </StackItem>
    </Stack>
  );
};

export default QuotaDimensionName;
