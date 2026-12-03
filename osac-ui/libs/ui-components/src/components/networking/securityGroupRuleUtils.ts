import type { MessageInitShape } from '@bufbuild/protobuf';
import { ConnectError } from '@connectrpc/connect';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import {
  ErrorInfoSchema,
  Protocol,
  type SecurityGroup,
  SecurityGroupState,
  type SecurityRule,
  SecurityRuleSchema,
} from '@osac/types';
import { intSchema } from '@osac/ui-components/validation/number';

import { buildCidrSchema } from '../../validation/cidr-validation';

export interface RuleFormValues {
  protocol: number;
  portFrom?: number;
  portTo?: number;
  ipv4Cidr: string;
}

export interface SecurityGroupRulesFormValues {
  ingress: RuleFormValues[];
  egress: RuleFormValues[];
}

export type RuleDirection = 'ingress' | 'egress';

export const showPortRange = (protocol: Protocol) =>
  protocol === Protocol.TCP || protocol === Protocol.UDP;

export const protocolToString = (protocol: Protocol, t: TFunction): string => {
  switch (protocol) {
    case Protocol.TCP:
      return t('TCP');
    case Protocol.UDP:
      return t('UDP');
    case Protocol.ICMP:
      return t('ICMP');
    case Protocol.ALL:
      return t('All');
    default:
      return t('Unknown');
  }
};

// ICMP is not offered for a new rule: the API rejects it when a network manager
// lacks the ICMP capability, and All includes it. A stored ICMP rule keeps its
// option while it is edited.
export const protocolOptions = (t: TFunction, currentProtocol?: Protocol) => [
  { value: Protocol.TCP, label: protocolToString(Protocol.TCP, t) },
  { value: Protocol.UDP, label: protocolToString(Protocol.UDP, t) },
  ...(currentProtocol === Protocol.ICMP
    ? [{ value: Protocol.ICMP, label: protocolToString(Protocol.ICMP, t) }]
    : []),
  { value: Protocol.ALL, label: protocolToString(Protocol.ALL, t) },
];

export const emptyRuleFormValues = (): RuleFormValues => ({
  protocol: Protocol.TCP,
  portFrom: undefined,
  portTo: undefined,
  ipv4Cidr: '',
});

export const ruleToFormValues = (rule: SecurityRule): RuleFormValues => ({
  protocol: rule.protocol,
  portFrom: rule.portFrom,
  portTo: rule.portTo,
  ipv4Cidr: rule.ipv4Cidr ?? '',
});

export const formValuesToRule = (
  values: RuleFormValues,
): MessageInitShape<typeof SecurityRuleSchema> => {
  const rule: MessageInitShape<typeof SecurityRuleSchema> = {
    protocol: values.protocol,
  };

  if (values.ipv4Cidr) {
    rule.ipv4Cidr = values.ipv4Cidr;
  }

  if (showPortRange(values.protocol)) {
    rule.portFrom = values.portFrom;
    rule.portTo = values.portTo;
  }

  return rule;
};

export const rulesToFormValues = (rules?: SecurityRule[]): RuleFormValues[] =>
  (rules ?? []).map(ruleToFormValues);

export const formValuesToRules = (rules: RuleFormValues[]) => rules.map(formValuesToRule);

const ruleValidationSchema = (t: TFunction) =>
  Yup.lazy((values: RuleFormValues | undefined) => {
    const needsPorts = showPortRange(values?.protocol ?? Protocol.TCP);
    return Yup.object({
      protocol: Yup.number().required(t('Protocol is required')),
      portFrom: needsPorts
        ? intSchema(t, 1, 65535).required(t('Port From is required for TCP/UDP'))
        : Yup.mixed(),
      portTo: needsPorts
        ? intSchema(t, values?.portFrom || 1, 65535).required(t('Port To is required for TCP/UDP'))
        : Yup.mixed(),
      ipv4Cidr: buildCidrSchema(t, 'ipv4').required(t('IPv4 CIDR is required')),
    });
  });

export const buildRulesValidationSchema = (t: TFunction) =>
  Yup.object({
    ingress: Yup.array().of(ruleValidationSchema(t)),
    egress: Yup.array().of(ruleValidationSchema(t)),
  });

const isAutomaticSecurityGroup = (securityGroup: SecurityGroup): boolean =>
  securityGroup.metadata?.labels?.['osac.openshift.io/auto-created'] === 'true' ||
  Boolean(securityGroup.metadata?.name?.startsWith('auto-sg-'));

/**
 * Why the Edit rules page cannot be opened for this group, or undefined when it
 * can. Auto-created groups are read-only; everything except a ready or failed
 * group is unavailable, including a ready group that is still updating.
 */
export const securityGroupRulesEditingDisabledReason = (
  securityGroup: SecurityGroup | undefined,
  t: TFunction,
): string | undefined => {
  if (!securityGroup) {
    return undefined;
  }

  if (isAutomaticSecurityGroup(securityGroup)) {
    return t('Automatic security group rules cannot be edited.');
  }

  const state = securityGroup.status?.state;
  if (state === SecurityGroupState.DELETING) {
    return t('Rules cannot be edited while the security group is being deleted.');
  }

  const updating =
    state === SecurityGroupState.READY && securityGroup.status?.message?.startsWith('Updating');

  if (updating || (state !== SecurityGroupState.READY && state !== SecurityGroupState.FAILED)) {
    return t('Available when the security group is Ready or Failed.');
  }

  return undefined;
};

// The API rejects an ICMP rule when the deployment's network managers cannot
// apply it. The stable reason is the signal; the message is for display only.
export const SECURITY_GROUP_ICMP_UNSUPPORTED_REASON = 'SECURITY_GROUP_ICMP_UNSUPPORTED';

export const isIcmpRejection = (error: unknown): boolean =>
  error instanceof ConnectError &&
  error
    .findDetails(ErrorInfoSchema)
    .some((info) => info.reason === SECURITY_GROUP_ICMP_UNSUPPORTED_REASON);
