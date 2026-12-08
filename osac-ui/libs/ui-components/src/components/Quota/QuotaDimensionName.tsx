import { Content, Stack, StackItem } from '@patternfly/react-core';

import { describeQuotaDimension } from './quotaDimensions';

interface QuotaDimensionNameProps {
  dimension: string;
  secondary?: 'id' | 'domain' | 'none';
}

/** The dimension label with its id or domain underneath, shared by every quota table. */
const QuotaDimensionName = ({ dimension, secondary = 'domain' }: QuotaDimensionNameProps) => {
  const info = describeQuotaDimension(dimension);
  return (
    <Stack>
      <StackItem>
        <Content component="p">{info.label}</Content>
      </StackItem>
      {secondary !== 'none' ? (
        <StackItem>
          <Content component="small">{secondary === 'id' ? info.id : info.domain}</Content>
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default QuotaDimensionName;
