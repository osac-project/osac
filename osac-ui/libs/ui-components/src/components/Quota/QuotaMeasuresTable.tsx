import {
  Content,
  Flex,
  FlexItem,
  Label,
  Progress,
  ProgressMeasureLocation,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { QuotaUsageDimension } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { describeQuotaDimension } from './quotaDimensions';

interface QuotaMeasuresTableProps {
  dimensions: readonly QuotaUsageDimension[];
}

const status = (dimension: QuotaUsageDimension, t: (key: string) => string): string => {
  if (dimension.limit <= 0n) {
    return dimension.usage > 0n ? t('Over limit') : t('OK');
  }
  if (dimension.usage > dimension.limit) {
    return t('Over limit');
  }
  if (dimension.usage === dimension.limit) {
    return t('Critical');
  }
  const percent = (Number(dimension.usage) / Number(dimension.limit)) * 100;
  return percent >= 75 ? t('Near limit') : t('OK');
};

const percentOf = (dimension: QuotaUsageDimension): number | undefined => {
  if (dimension.limit <= 0n) {
    return undefined;
  }
  return Math.round((Number(dimension.usage) / Number(dimension.limit)) * 100);
};

const domainLabel = (domain: string): string =>
  (
    ({
      Compute: 'Virtual machines',
      Storage: 'Block storage',
    }) as Record<string, string>
  )[domain] ?? domain;

const chipColor = (label: string): 'red' | 'orange' | 'green' => {
  if (label === 'Critical') {
    return 'red';
  }
  if (label === 'Over limit' || label === 'Near limit') {
    return 'orange';
  }
  return 'green';
};

const QuotaMeasuresTable = ({ dimensions }: QuotaMeasuresTableProps) => {
  const { t } = useTranslation();
  const rows = dimensions
    .map((dimension) => ({ dimension, info: describeQuotaDimension(dimension.dimension) }))
    .sort((left, right) => left.info.order - right.info.order);

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="h3">{t('All measures')}</Content>
      </StackItem>
      <StackItem>
        <Table aria-label={t('All quota measures')} variant="compact">
          <Thead>
            <Tr>
              <Th>{t('Measure')}</Th>
              <Th>{t('Status')}</Th>
              <Th>{t('Usage')}</Th>
            </Tr>
          </Thead>
          <Tbody>
            {rows.map(({ dimension, info }) => {
              const label = status(dimension, t);
              const percent = percentOf(dimension);
              return (
                <Tr key={dimension.dimension}>
                  <Td dataLabel={t('Measure')}>
                    <Stack>
                      <StackItem>
                        <strong>{info.label}</strong>
                      </StackItem>
                      <StackItem>
                        <Content component="small">{domainLabel(info.domain)}</Content>
                      </StackItem>
                    </Stack>
                  </Td>
                  <Td dataLabel={t('Status')}>
                    <Label color={chipColor(label)} isCompact>
                      {label}
                    </Label>
                  </Td>
                  <Td dataLabel={t('Usage')}>
                    <Stack>
                      <StackItem>
                        <Content component="p">
                          {t('{{used}} / {{limit}} {{unit}}', {
                            used: dimension.usage.toString(),
                            limit: dimension.limit.toString(),
                            unit: info.unit,
                          })}
                        </Content>
                      </StackItem>
                      <StackItem>
                        {percent !== undefined ? (
                          <Flex
                            alignItems={{ default: 'alignItemsCenter' }}
                            spaceItems={{ default: 'spaceItemsSm' }}
                          >
                            <FlexItem grow={{ default: 'grow' }}>
                              <Progress
                                value={Math.min(100, percent)}
                                measureLocation={ProgressMeasureLocation.none}
                                size="sm"
                                aria-label={t('{{label}} usage', { label: info.label })}
                              />
                            </FlexItem>
                            <FlexItem>
                              <Content component="p">{`${percent}%`}</Content>
                            </FlexItem>
                          </Flex>
                        ) : null}
                      </StackItem>
                    </Stack>
                  </Td>
                </Tr>
              );
            })}
          </Tbody>
        </Table>
      </StackItem>
    </Stack>
  );
};

export default QuotaMeasuresTable;
