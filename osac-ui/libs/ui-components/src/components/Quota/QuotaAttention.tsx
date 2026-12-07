import { ChartDonut } from '@patternfly/react-charts/victory';
import {
  Content,
  Flex,
  FlexItem,
  Gallery,
  GalleryItem,
  Label,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { QuotaUsageDimension } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { describeQuotaDimension } from './quotaDimensions';

interface QuotaAttentionProps {
  dimensions: readonly QuotaUsageDimension[];
}

const severity = (dimension: QuotaUsageDimension): number => {
  if (dimension.limit <= 0n) {
    return dimension.usage > 0n ? 3 : -1;
  }
  if (dimension.usage > dimension.limit) {
    return 3;
  }
  if (dimension.usage === dimension.limit) {
    return 2;
  }
  const percent = (Number(dimension.usage) / Number(dimension.limit)) * 100;
  return percent >= 75 ? 1 : 0;
};

const statusLabel = (dimension: QuotaUsageDimension, t: (key: string) => string): string => {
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

const statusColor = (label: string): 'red' | 'orange' | 'green' => {
  if (label === 'Critical') {
    return 'red';
  }
  if (label === 'Over limit' || label === 'Near limit') {
    return 'orange';
  }
  return 'green';
};

const ringTitle = (dimension: QuotaUsageDimension): string => {
  if (dimension.limit <= 0n) {
    return dimension.usage > 0n ? '∞' : '0%';
  }
  const percent = (Number(dimension.usage) / Number(dimension.limit)) * 100;
  if (dimension.usage > dimension.limit) {
    return `${Math.round(percent)}+`;
  }
  return `${Math.round(percent)}%`;
};

const ringValue = (dimension: QuotaUsageDimension): number => {
  if (dimension.limit <= 0n) {
    return dimension.usage > 0n ? 100 : 0;
  }
  return Math.min(100, (Number(dimension.usage) / Number(dimension.limit)) * 100);
};

const QuotaAttention = ({ dimensions }: QuotaAttentionProps) => {
  const { t } = useTranslation();
  const attention = dimensions
    .filter((dimension) => severity(dimension) > 0)
    .sort((left, right) => severity(right) - severity(left));

  if (attention.length === 0) {
    return null;
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h3" size="lg">
          {t('Needs attention ({{total}})', { total: attention.length })}
        </Title>
      </StackItem>
      <StackItem>
        <Gallery hasGutter minWidths={{ default: '240px' }}>
          {attention.map((dimension) => {
            const info = describeQuotaDimension(dimension.dimension);
            const label = statusLabel(dimension, t);
            const ringColor = label === 'Near limit' ? 'orange' : 'red';
            return (
              <GalleryItem key={dimension.dimension}>
                <Stack>
                  <StackItem>
                    <Flex justifyContent={{ default: 'justifyContentCenter' }}>
                      <FlexItem>
                        <ChartDonut
                          ariaTitle={t('{{label}} usage', { label: info.label })}
                          ariaDesc={t('{{used}} of {{limit}} used', {
                            used: dimension.usage.toString(),
                            limit: dimension.limit.toString(),
                          })}
                          data={[
                            { x: t('Used'), y: ringValue(dimension) },
                            { x: t('Available'), y: 100 - ringValue(dimension) },
                          ]}
                          labels={() => ''}
                          title={ringTitle(dimension)}
                          width={190}
                          height={190}
                          innerRadius={68}
                          themeColor={ringColor}
                          constrainToVisibleArea
                        />
                      </FlexItem>
                    </Flex>
                  </StackItem>
                  <StackItem>
                    <Flex
                      justifyContent={{ default: 'justifyContentCenter' }}
                      spaceItems={{ default: 'spaceItemsSm' }}
                    >
                      <FlexItem>
                        <Content component="p">
                          <strong>{info.label}</strong>
                        </Content>
                      </FlexItem>
                      <FlexItem>
                        <Label color={statusColor(label)} isCompact>
                          {label}
                        </Label>
                      </FlexItem>
                    </Flex>
                  </StackItem>
                  <StackItem>
                    <Content component="p" className="pf-v6-u-text-align-center">
                      {t('{{used}} / {{limit}} {{unit}}', {
                        used: dimension.usage.toString(),
                        limit: dimension.limit.toString(),
                        unit: info.unit,
                      })}
                    </Content>
                  </StackItem>
                </Stack>
              </GalleryItem>
            );
          })}
        </Gallery>
      </StackItem>
    </Stack>
  );
};

export default QuotaAttention;
