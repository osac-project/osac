import { Stack } from '@patternfly/react-core';

import { SecurityGroupRuleRows } from './SecurityGroupRuleRows';

export const SecurityGroupRuleSections = () => (
  <Stack hasGutter>
    <SecurityGroupRuleRows direction="ingress" />
    <SecurityGroupRuleRows direction="egress" />
  </Stack>
);

export default SecurityGroupRuleSections;
