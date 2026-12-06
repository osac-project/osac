import {
  Card,
  CardBody,
  Content,
  Flex,
  FlexItem,
  Gallery,
  GalleryItem,
  Label,
  Progress,
  ProgressMeasureLocation,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';

import type { QuotaUsageDimension } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  describeQuotaDimension,
  quotaPercent,
  quotaStatusLabel,
  quotaTone,
} from './quotaDimensions';

interface QuotaUsageGridProps {
  dimensions: readonly QuotaUsageDimension[];
  emptyMessage?: string;
}

const toneColor = {
  danger: 'red',
  warning: 'orange',
  success: 'green',
  info: 'grey',
} as const;

const progressVariant = {
  danger: 'danger',
  warning: 'warning',
  success: 'success',
  info: undefined,
} as const;

/** Read-only usage meters shared by the tenant ceiling and every project view. */
const QuotaUsageGrid = ({ dimensions, emptyMessage }: QuotaUsageGridProps) => {
  const { t } = useTranslation();

  if (dimensions.length === 0) {
    return (
      <Content component="p">
        {emptyMessage ?? t('No quota dimensions are reported for this scope.')}
      </Content>
    );
  }

  return (
    <Gallery hasGutter minWidths={{ default: '260px' }}>
      {dimensions.map((dimension) => {
        const info = describeQuotaDimension(dimension.dimension);
        const percent = quotaPercent(dimension.usage, dimension.limit);
        const tone = quotaTone(dimension.usage, dimension.limit);
        return (
          <GalleryItem key={dimension.dimension}>
            <Card isCompact>
              <CardBody>
                <Stack hasGutter>
                  <StackItem>
                    <Flex
                      justifyContent={{ default: 'justifyContentSpaceBetween' }}
                      alignItems={{ default: 'alignItemsCenter' }}
                    >
                      <FlexItem>
                        <Title headingLevel="h4" size="md">
                          {info.label}
                        </Title>
                      </FlexItem>
                      <FlexItem>
                        <Label color={toneColor[tone]} isCompact>
                          {quotaStatusLabel(t, dimension.usage, dimension.limit)}
                        </Label>
                      </FlexItem>
                    </Flex>
                  </StackItem>
                  <StackItem>
                    <Content component="p">
                      {dimension.limit > 0n
                        ? t('{{used}} of {{limit}} {{unit}}', {
                            used: dimension.usage.toString(),
                            limit: dimension.limit.toString(),
                            unit: info.unit,
                          })
                        : t('{{used}} {{unit}} used — limit 0, new usage is refused', {
                            used: dimension.usage.toString(),
                            unit: info.unit,
                          })}
                    </Content>
                    {percent !== undefined ? (
                      <Progress
                        value={percent}
                        measureLocation={ProgressMeasureLocation.none}
                        size="sm"
                        variant={progressVariant[tone]}
                        aria-label={t('{{label}} usage', { label: info.label })}
                      />
                    ) : null}
                  </StackItem>
                </Stack>
              </CardBody>
            </Card>
          </GalleryItem>
        );
      })}
    </Gallery>
  );
};

export default QuotaUsageGrid;
