import { Button, EmptyState, EmptyStateActions, EmptyStateBody } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { SecurityRule } from '@osac/types';

import { protocolToString } from './securityGroupRuleUtils';
import { useTranslation } from '../../hooks/useTranslation';

interface SecurityGroupRulesTableProps {
  rules: SecurityRule[];
  direction: 'ingress' | 'egress';
  onEditRules?: () => void;
}

const formatPortRange = (portFrom?: number, portTo?: number): string => {
  if (portFrom === undefined && portTo === undefined) {
    return '—';
  }
  if (portFrom === portTo) {
    return String(portFrom);
  }
  return `${portFrom ?? '—'}-${portTo ?? '—'}`;
};

const formatCidr = (ipv4Cidr?: string): string => ipv4Cidr || '—';

export const SecurityGroupRulesTable = ({
  rules,
  direction,
  onEditRules,
}: SecurityGroupRulesTableProps) => {
  const { t } = useTranslation();

  const cidrLabel = direction === 'ingress' ? t('Source CIDR') : t('Destination CIDR');

  if (rules.length === 0) {
    return (
      <EmptyState
        titleText={direction === 'ingress' ? t('No inbound rules') : t('No outbound rules')}
        headingLevel="h3"
        variant="sm"
      >
        <EmptyStateBody>
          {direction === 'ingress'
            ? t('Incoming traffic is blocked until you add a rule.')
            : t('Outgoing traffic is blocked until you add a rule.')}
        </EmptyStateBody>
        {onEditRules && (
          <EmptyStateActions className="pf-v6-u-mt-lg">
            <Button variant="link" onClick={onEditRules}>
              {t('Edit rules')}
            </Button>
          </EmptyStateActions>
        )}
      </EmptyState>
    );
  }

  return (
    <Table
      aria-label={direction === 'ingress' ? t('Ingress rules') : t('Egress rules')}
      variant="compact"
      borders
    >
      <Thead>
        <Tr>
          <Th>{t('Protocol')}</Th>
          <Th>{t('Port range')}</Th>
          <Th>{cidrLabel}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {rules.map((rule, index) => (
          <Tr key={index}>
            <Td dataLabel={t('Protocol')}>{protocolToString(rule.protocol, t)}</Td>
            <Td dataLabel={t('Port range')}>{formatPortRange(rule.portFrom, rule.portTo)}</Td>
            <Td dataLabel={cidrLabel}>{formatCidr(rule.ipv4Cidr)}</Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  );
};
