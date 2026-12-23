import { Card, CardBody, CardTitle, Content, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { AddressPlan } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';

interface NetworkClassAddressPlanCardProps {
  addressPlan?: AddressPlan;
}

const EMPTY_VALUE = '—';

// Shares are multiples of 1/16, so rounding to two decimals keeps values like
// 6.25 exact while avoiding floating point noise.
export const formatShare = (share: number): string => `${Math.round(share * 10000) / 100}%`;

const NetworkClassAddressPlanCard = ({ addressPlan }: NetworkClassAddressPlanCardProps) => {
  const { t } = useTranslation();

  const columnLabels = {
    range: t('Range'),
    share: t('Share'),
    usedFor: t('Used for'),
  };

  const rows = [
    {
      range: t('Virtual machines'),
      share: addressPlan ? formatShare(addressPlan.overlay) : EMPTY_VALUE,
      usedFor: t('Addresses from the Kubernetes manager'),
    },
    {
      range: t('Fabric'),
      share: addressPlan ? formatShare(addressPlan.fabric) : EMPTY_VALUE,
      usedFor: t('Fabric DHCP for bare-metal servers and cluster workers, and provider devices'),
    },
    {
      range: t('Cluster ingress'),
      share: addressPlan ? formatShare(addressPlan.lbVip) : EMPTY_VALUE,
      usedFor: t('Addresses reserved for cluster ingress'),
    },
  ];

  return (
    <Card>
      <CardTitle>{t('Subnet address plan')}</CardTitle>
      <CardBody>
        <Stack hasGutter>
          <StackItem>
            <Content component="p">
              {t("How each subnet's addresses are split when it is created. Set at installation.")}
            </Content>
          </StackItem>
          <StackItem>
            <Table aria-label={t('Subnet address plan')} variant="compact">
              <Thead>
                <Tr>
                  <Th>{columnLabels.range}</Th>
                  <Th>{columnLabels.share}</Th>
                  <Th>{columnLabels.usedFor}</Th>
                </Tr>
              </Thead>
              <Tbody>
                {rows.map((row) => (
                  <Tr key={row.range}>
                    <Td dataLabel={columnLabels.range}>{row.range}</Td>
                    <Td dataLabel={columnLabels.share}>{row.share}</Td>
                    <Td dataLabel={columnLabels.usedFor}>{row.usedFor}</Td>
                  </Tr>
                ))}
              </Tbody>
            </Table>
          </StackItem>
        </Stack>
      </CardBody>
    </Card>
  );
};

export default NetworkClassAddressPlanCard;
