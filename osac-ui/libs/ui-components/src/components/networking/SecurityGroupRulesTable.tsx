import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { SecurityRule } from '@osac/types';

import { protocolToString } from './securityGroupRuleUtils';
import { useTranslation } from '../../hooks/useTranslation';
import { SubtleContent } from '../SubtleContent/SubtleContent';

interface SecurityGroupRulesTableProps {
  rules: SecurityRule[];
  direction: 'ingress' | 'egress';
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

export const SecurityGroupRulesTable = ({ rules, direction }: SecurityGroupRulesTableProps) => {
  const { t } = useTranslation();

  const cidrLabel = direction === 'ingress' ? t('Source CIDR') : t('Destination CIDR');

  if (rules.length === 0) {
    return (
      <SubtleContent component="p">
        {direction === 'ingress' ? t('No inbound rules') : t('No outbound rules')}
      </SubtleContent>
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
