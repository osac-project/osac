import { Content, Stack, StackItem } from '@patternfly/react-core';

import { describeQuotaDimension } from './quotaDimensions';

interface QuotaDimensionNameProps {
  dimension: string;
  secondary?: 'id' | 'domain';
}

/** The dimension label with its id or domain underneath, shared by every quota table. */
const QuotaDimensionName = ({ dimension, secondary = 'domain' }: QuotaDimensionNameProps) => {
  const info = describeQuotaDimension(dimension);
  return (
    <Stack>
      <StackItem>
        <Content component="p">{info.label}</Content>
      </StackItem>
      <StackItem>
        <Content component="small">{secondary === 'id' ? info.id : info.domain}</Content>
      </StackItem>
    </Stack>
  );
};

export default QuotaDimensionName;
