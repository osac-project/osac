import { describe, expect, it } from 'vitest';

import {
  ConditionStatus,
  Protocol,
  type SecurityGroup,
  SecurityGroupConditionType,
  SecurityGroupState,
  type SecurityRule,
} from '@osac/types';

import {
  buildRulesValidationSchema,
  emptyRuleFormValues,
  formValuesToRule,
  formValuesToRules,
  isSecurityGroupApplyingRules,
  protocolOptions,
  protocolToString,
  ruleToFormValues,
  rulesToFormValues,
  securityGroupDeleteDisabledReason,
  securityGroupRulesEditingDisabledReason,
} from './securityGroupRuleUtils';
import { tIdentity, tWithInterpolation } from '../../test-utils/i18n';

const rule = (overrides: Partial<SecurityRule> = {}): SecurityRule =>
  ({
    $typeName: 'osac.public.v1.SecurityRule',
    protocol: Protocol.TCP,
    portFrom: 443,
    portTo: 443,
    ipv4Cidr: '0.0.0.0/0',
    ...overrides,
  }) as SecurityRule;

const securityGroup = (overrides: Record<string, unknown> = {}): SecurityGroup =>
  ({
    $typeName: 'osac.public.v1.SecurityGroup',
    id: 'sg-1',
    metadata: { $typeName: 'osac.public.v1.Metadata', name: 'sg-web' },
    spec: { ingress: [], egress: [] },
    status: { state: SecurityGroupState.READY },
    ...overrides,
  }) as unknown as SecurityGroup;

describe('securityGroupRuleUtils', () => {
  describe('protocolToString', () => {
    it.each([
      [Protocol.TCP, 'TCP'],
      [Protocol.UDP, 'UDP'],
      [Protocol.ICMP, 'ICMP'],
      [Protocol.ALL, 'All'],
      [Protocol.UNSPECIFIED, 'Unknown'],
    ])('renders protocol %s as %s', (protocol, expected) => {
      expect(protocolToString(protocol, tIdentity)).toBe(expected);
    });
  });

  describe('protocolOptions', () => {
    it('offers TCP, UDP and All for a new rule', () => {
      expect(protocolOptions(tIdentity).map(({ value }) => value)).toEqual([
        Protocol.TCP,
        Protocol.UDP,
        Protocol.ALL,
      ]);
    });

    it('keeps ICMP for a stored ICMP rule', () => {
      expect(protocolOptions(tIdentity, Protocol.ICMP).map(({ value }) => value)).toEqual([
        Protocol.TCP,
        Protocol.UDP,
        Protocol.ICMP,
        Protocol.ALL,
      ]);
    });
  });

  describe('rule form conversion', () => {
    it('starts a new row with TCP, no ports and no CIDR', () => {
      expect(emptyRuleFormValues()).toEqual({
        protocol: Protocol.TCP,
        portFrom: undefined,
        portTo: undefined,
        ipv4Cidr: '',
      });
    });

    it('round-trips a TCP rule', () => {
      const values = ruleToFormValues(rule());
      expect(values).toEqual({
        protocol: Protocol.TCP,
        portFrom: 443,
        portTo: 443,
        ipv4Cidr: '0.0.0.0/0',
      });
      expect(formValuesToRule(values)).toEqual({
        protocol: Protocol.TCP,
        portFrom: 443,
        portTo: 443,
        ipv4Cidr: '0.0.0.0/0',
      });
    });

    it('drops ports for an All rule', () => {
      const values = ruleToFormValues(
        rule({ protocol: Protocol.ALL, portFrom: undefined, portTo: undefined }),
      );
      expect(formValuesToRule(values)).toEqual({ protocol: Protocol.ALL, ipv4Cidr: '0.0.0.0/0' });
    });

    it('omits an empty CIDR', () => {
      expect(
        formValuesToRule({
          protocol: Protocol.ALL,
          portFrom: undefined,
          portTo: undefined,
          ipv4Cidr: '',
        }),
      ).toEqual({ protocol: Protocol.ALL });
    });

    it('maps complete rule lists', () => {
      const rules = [rule(), rule({ protocol: Protocol.ALL, ipv4Cidr: '10.0.0.0/8' })];
      expect(formValuesToRules(rulesToFormValues(rules))).toHaveLength(2);
      expect(formValuesToRules(rulesToFormValues(rules))[1]).toEqual({
        protocol: Protocol.ALL,
        ipv4Cidr: '10.0.0.0/8',
      });
    });
  });

  describe('validation', () => {
    const schema = buildRulesValidationSchema(tIdentity);

    it('accepts a TCP rule with a port range and canonical CIDR', async () => {
      await expect(
        schema.validate({
          ingress: [ruleToFormValues(rule())],
          egress: [],
        }),
      ).resolves.toBeDefined();
    });

    it('accepts an All rule without ports', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.ALL,
              portFrom: undefined,
              portTo: undefined,
              ipv4Cidr: '0.0.0.0/0',
            },
          ],
          egress: [],
        }),
      ).resolves.toBeDefined();
    });

    it('requires ports for TCP and UDP', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.UDP,
              portFrom: undefined,
              portTo: undefined,
              ipv4Cidr: '0.0.0.0/0',
            },
          ],
          egress: [],
        }),
      ).rejects.toThrow(/Port (From|To) is required for TCP\/UDP/);
    });

    it('requires portTo to be at least portFrom', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.TCP,
              portFrom: 500,
              portTo: 100,
              ipv4Cidr: '0.0.0.0/0',
            },
          ],
          egress: [],
        }),
      ).rejects.toThrow(/Must be at least/);
    });

    it('rejects ports outside 1-65535', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.TCP,
              portFrom: 70000,
              portTo: 70001,
              ipv4Cidr: '0.0.0.0/0',
            },
          ],
          egress: [],
        }),
      ).rejects.toThrow(/Must be at most/);
    });

    it('requires a canonical IPv4 CIDR', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.TCP,
              portFrom: 443,
              portTo: 443,
              ipv4Cidr: '10.0.0.5/8',
            },
          ],
          egress: [],
        }),
      ).rejects.toThrow(/Use .* instead\./);
    });

    it('requires a CIDR', async () => {
      await expect(
        schema.validate({
          ingress: [
            {
              protocol: Protocol.TCP,
              portFrom: 443,
              portTo: 443,
              ipv4Cidr: '',
            },
          ],
          egress: [],
        }),
      ).rejects.toThrow('IPv4 CIDR is required');
    });
  });

  describe('securityGroupRulesEditingDisabledReason', () => {
    it.each([
      ['READY', securityGroup(), undefined],
      ['FAILED', securityGroup({ status: { state: SecurityGroupState.FAILED } }), undefined],
      [
        'READY with an unrelated message',
        securityGroup({ status: { state: SecurityGroupState.READY, message: 'Rules synced' } }),
        undefined,
      ],
      [
        'READY while applying rules',
        securityGroup({ status: { state: SecurityGroupState.READY, message: 'Updating' } }),
        undefined,
      ],
      [
        'READY with the fixed updating message',
        securityGroup({
          status: { state: SecurityGroupState.READY, message: 'SecurityGroup rules are updating.' },
        }),
        'Available when the security group is Ready or Failed.',
      ],
      [
        'PENDING',
        securityGroup({ status: { state: SecurityGroupState.PENDING } }),
        'Available when the security group is Ready or Failed.',
      ],
      [
        'DELETING',
        securityGroup({ status: { state: SecurityGroupState.DELETING } }),
        'Rules cannot be edited while the security group is being deleted.',
      ],
      [
        'UNSPECIFIED',
        securityGroup({ status: { state: SecurityGroupState.UNSPECIFIED } }),
        'Available when the security group is Ready or Failed.',
      ],
      [
        'unknown state',
        securityGroup({ status: { state: 99 } }),
        'Available when the security group is Ready or Failed.',
      ],
      [
        'automatic label',
        securityGroup({
          metadata: { name: 'sg-web', labels: { 'osac.openshift.io/auto-created': 'true' } },
        }),
        'Automatic security group rules cannot be edited.',
      ],
      [
        'auto-sg name',
        securityGroup({ metadata: { name: 'auto-sg-web' } }),
        'Automatic security group rules cannot be edited.',
      ],
      [
        'auto-created-for label',
        securityGroup({
          metadata: { name: 'sg-web', labels: { 'osac.openshift.io/auto-created-for': 'vm-1' } },
        }),
        'Automatic security group rules cannot be edited.',
      ],
      [
        'automatic group that is also FAILED',
        securityGroup({
          metadata: { name: 'sg-web', labels: { 'osac.openshift.io/auto-created': 'true' } },
          status: { state: SecurityGroupState.FAILED },
        }),
        'Automatic security group rules cannot be edited.',
      ],
    ])('reports the reason for %s', (_label, sg, expected) => {
      expect(securityGroupRulesEditingDisabledReason(sg, tIdentity)).toBe(expected);
    });

    it('returns undefined when the group is not loaded', () => {
      expect(securityGroupRulesEditingDisabledReason(undefined, tIdentity)).toBeUndefined();
    });
  });

  describe('isSecurityGroupApplyingRules', () => {
    const readyCondition = (
      overrides: Record<string, unknown> = {},
    ): { $typeName: string; type: number; status: number; reason?: string } =>
      ({
        $typeName: 'osac.public.v1.SecurityGroupCondition',
        type: SecurityGroupConditionType.READY,
        status: ConditionStatus.TRUE,
        ...overrides,
      }) as never;

    it('is true while the READY condition is absent', () => {
      const sg = securityGroup({ status: { state: SecurityGroupState.READY, conditions: [] } });
      expect(isSecurityGroupApplyingRules(sg)).toBe(true);
    });

    it('is true while the READY condition reason is Updating', () => {
      const sg = securityGroup({
        status: {
          state: SecurityGroupState.READY,
          message: 'Updating rules in AAP job 9003',
          conditions: [readyCondition({ reason: 'Updating' })],
        },
      });
      expect(isSecurityGroupApplyingRules(sg)).toBe(true);
    });

    it.each(['Succeeded', 'ProvisioningDisabled'])('is false when the reason is %s', (reason) => {
      const sg = securityGroup({
        status: {
          state: SecurityGroupState.READY,
          conditions: [readyCondition({ reason })],
        },
      });
      expect(isSecurityGroupApplyingRules(sg)).toBe(false);
    });

    it('is false for a group that is not READY', () => {
      const sg = securityGroup({
        status: {
          state: SecurityGroupState.PENDING,
          conditions: [readyCondition({ reason: 'Updating' })],
        },
      });
      expect(isSecurityGroupApplyingRules(sg)).toBe(false);
    });
  });

  describe('securityGroupDeleteDisabledReason', () => {
    it('reports a tenant default as System managed', () => {
      expect(
        securityGroupDeleteDisabledReason(
          securityGroup({
            metadata: { name: 'sg-default', labels: { 'osac.openshift.io/default': 'true' } },
          }),
          [],
          tIdentity,
        ),
      ).toBe('System managed');
    });

    it('reports an auto-created group with a deletion explanation', () => {
      expect(
        securityGroupDeleteDisabledReason(
          securityGroup({
            metadata: { name: 'sg-web', labels: { 'osac.openshift.io/auto-created-for': 'vm-1' } },
          }),
          [],
          tIdentity,
        ),
      ).toBe('Automatic security groups cannot be deleted.');
    });

    it('names the workload that uses the group', () => {
      expect(
        securityGroupDeleteDisabledReason(
          securityGroup(),
          [{ id: 'vm-1', name: 'web-1', kind: 'virtual machine' }],
          tWithInterpolation,
        ),
      ).toBe('Used by virtual machine web-1. Delete it first.');
    });

    it('summarizes additional workloads', () => {
      expect(
        securityGroupDeleteDisabledReason(
          securityGroup(),
          [
            { id: 'vm-1', name: 'web-1', kind: 'virtual machine' },
            { id: 'vm-2', name: 'web-2', kind: 'virtual machine' },
          ],
          tWithInterpolation,
        ),
      ).toBe('Used by virtual machine web-1 and 1 more. Delete them first.');
    });

    it('reports a deleting group', () => {
      expect(
        securityGroupDeleteDisabledReason(
          securityGroup({ status: { state: SecurityGroupState.DELETING } }),
          [],
          tIdentity,
        ),
      ).toBe('This security group is being deleted.');
    });

    it('allows an ordinary ready group', () => {
      expect(securityGroupDeleteDisabledReason(securityGroup(), [], tIdentity)).toBeUndefined();
    });

    it('returns undefined before the group loads', () => {
      expect(securityGroupDeleteDisabledReason(undefined, [], tIdentity)).toBeUndefined();
    });
  });
});
