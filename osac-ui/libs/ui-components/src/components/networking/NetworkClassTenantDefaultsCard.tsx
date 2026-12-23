import {
  Card,
  CardBody,
  CardTitle,
  Content,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import { type NetworkDefaults, Protocol, type SecurityRule } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';
import { displayValue } from '../../utils/detailFormatters';

interface NetworkClassTenantDefaultsCardProps {
  defaults?: NetworkDefaults;
}

const EMPTY_VALUE = '—';

const protocolLabel = (protocol: Protocol | undefined, t: TFunction): string => {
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
      return EMPTY_VALUE;
  }
};

const usesPortRange = (protocol: Protocol | undefined): boolean =>
  protocol === Protocol.TCP || protocol === Protocol.UDP;

const portRangeText = (rule: SecurityRule): string => {
  if (!usesPortRange(rule.protocol) || rule.portFrom === undefined) {
    return EMPTY_VALUE;
  }
  return rule.portTo !== undefined && rule.portTo !== rule.portFrom
    ? `${rule.portFrom}-${rule.portTo}`
    : `${rule.portFrom}`;
};

interface RuleRow {
  direction: string;
  rule: SecurityRule;
}

const RulesTable = ({ rows }: { rows: RuleRow[] }) => {
  const { t } = useTranslation();

  const columnLabels = {
    direction: t('Direction'),
    protocol: t('Protocol'),
    portRange: t('Port range'),
    cidr: t('CIDR'),
  };

  return (
    <Table aria-label={t('Default security group rules')} variant="compact">
      <Thead>
        <Tr>
          <Th>{columnLabels.direction}</Th>
          <Th>{columnLabels.protocol}</Th>
          <Th>{columnLabels.portRange}</Th>
          <Th>{columnLabels.cidr}</Th>
        </Tr>
      </Thead>
      <Tbody>
        {rows.map(({ direction, rule }, index) => (
          <Tr key={`${direction}-${index}`}>
            <Td dataLabel={columnLabels.direction}>{direction}</Td>
            <Td dataLabel={columnLabels.protocol}>{protocolLabel(rule.protocol, t)}</Td>
            <Td dataLabel={columnLabels.portRange}>{portRangeText(rule)}</Td>
            <Td dataLabel={columnLabels.cidr}>{displayValue(rule.ipv4Cidr)}</Td>
          </Tr>
        ))}
      </Tbody>
    </Table>
  );
};

const NetworkClassTenantDefaultsCard = ({ defaults }: NetworkClassTenantDefaultsCardProps) => {
  const { t } = useTranslation();

  const rows: RuleRow[] = [
    ...(defaults?.ingressRules ?? []).map((rule) => ({ direction: t('Inbound'), rule })),
    ...(defaults?.egressRules ?? []).map((rule) => ({ direction: t('Outbound'), rule })),
  ];

  return (
    <Card>
      <CardTitle>{t('Tenant defaults')}</CardTitle>
      <CardBody>
        <Stack hasGutter>
          <StackItem>
            <Content component="p">
              {t(
                "What every tenant's default network, subnet and security group got. Set at installation.",
              )}
            </Content>
          </StackItem>
          <StackItem>
            <DescriptionList columnModifier={{ default: '2Col' }}>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Virtual network CIDR')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(defaults?.virtualNetworkIpv4Cidr)}
                </DescriptionListDescription>
              </DescriptionListGroup>
              <DescriptionListGroup>
                <DescriptionListTerm>{t('Subnet CIDR')}</DescriptionListTerm>
                <DescriptionListDescription>
                  {displayValue(defaults?.subnetIpv4Cidr)}
                </DescriptionListDescription>
              </DescriptionListGroup>
            </DescriptionList>
          </StackItem>
          <StackItem>
            <Title headingLevel="h3">{t('Default security group rules')}</Title>
          </StackItem>
          <StackItem>
            {rows.length === 0 ? (
              <Content component="p">{t('No default security group rules.')}</Content>
            ) : (
              <RulesTable rows={rows} />
            )}
          </StackItem>
        </Stack>
      </CardBody>
    </Card>
  );
};

export default NetworkClassTenantDefaultsCard;
