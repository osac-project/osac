import { Stack } from '@patternfly/react-core';

import { SecurityGroupRuleRows } from './SecurityGroupRuleRows';

interface SecurityGroupRuleSectionsProps {
  icmpRejected?: boolean;
}

export const SecurityGroupRuleSections = ({ icmpRejected }: SecurityGroupRuleSectionsProps) => (
  <Stack hasGutter>
    <SecurityGroupRuleRows direction="ingress" icmpRejected={icmpRejected} />
    <SecurityGroupRuleRows direction="egress" icmpRejected={icmpRejected} />
  </Stack>
);

export default SecurityGroupRuleSections;
