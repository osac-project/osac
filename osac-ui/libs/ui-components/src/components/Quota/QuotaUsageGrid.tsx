import {
  Card,
  CardBody,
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

import {
  describeQuotaDimension,
  quotaStatusLabel,
  quotaTone,
  quotaToneColor,
} from './quotaDimensions';
import QuotaUsageDonut from './QuotaUsageDonut';

interface QuotaUsageGridProps {
  dimensions: readonly QuotaUsageDimension[];
  emptyMessage?: string;
}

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
                        <QuotaUsageDonut
                          usage={dimension.usage}
                          limit={dimension.limit}
                          label={info.label}
                        />
                      </FlexItem>
                      <FlexItem>
                        <Stack>
                          <StackItem>
                            <Title headingLevel="h4" size="md">
                              {info.label}
                            </Title>
                          </StackItem>
                          <StackItem>
                            <Label color={quotaToneColor[tone]} isCompact>
                              {quotaStatusLabel(t, dimension.usage, dimension.limit)}
                            </Label>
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
                          </StackItem>
                        </Stack>
                      </FlexItem>
                    </Flex>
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
