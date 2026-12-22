import type { SecurityGroup } from '@osac/types';
import { SecurityGroupState } from '@osac/types';

import { isSecurityGroupApplyingRules } from './securityGroupRuleUtils';
import { useTranslation } from '../../hooks/useTranslation';
import { ResourceStatusLabel, type StatusKind } from '../Resource/ResourceStatusLabel';

interface SecurityGroupStatusLabelProps {
  securityGroup?: SecurityGroup;
}

const SECURITY_GROUP_STATUS_MAP: Record<SecurityGroupState, StatusKind> = {
  [SecurityGroupState.UNSPECIFIED]: 'unspecified',
  [SecurityGroupState.PENDING]: 'progressing',
  [SecurityGroupState.READY]: 'ready',
  [SecurityGroupState.FAILED]: 'failed',
  [SecurityGroupState.DELETING]: 'progressing',
};

const resolveSecurityGroupStatus = (
  securityGroup: SecurityGroup | undefined,
  t: ReturnType<typeof useTranslation>['t'],
): { status: StatusKind; text: string } => {
  if (securityGroup && isSecurityGroupApplyingRules(securityGroup)) {
    return { status: 'progressing', text: t('Applying rules') };
  }

  const state = securityGroup?.status?.state;
  const status =
    state !== undefined && state in SECURITY_GROUP_STATUS_MAP
      ? SECURITY_GROUP_STATUS_MAP[state]
      : SECURITY_GROUP_STATUS_MAP[SecurityGroupState.UNSPECIFIED];

  switch (state) {
    case SecurityGroupState.PENDING:
      return { status, text: t('Provisioning') };
    case SecurityGroupState.READY:
      return { status, text: t('Ready') };
    case SecurityGroupState.FAILED:
      return { status, text: t('Failed') };
    case SecurityGroupState.DELETING:
      return { status, text: t('Deleting') };
    case SecurityGroupState.UNSPECIFIED:
    default:
      return { status, text: t('Unknown') };
  }
};

export const SecurityGroupStatusLabel = ({ securityGroup }: SecurityGroupStatusLabelProps) => {
  const { t } = useTranslation();
  const { status, text } = resolveSecurityGroupStatus(securityGroup, t);

  return <ResourceStatusLabel status={status} text={text} />;
};
