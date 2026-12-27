import {
  Content,
  Progress,
  ProgressMeasureLocation,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  quotaPercent,
  quotaProgressVariant,
  quotaTone,
  quotaUnitForValue,
} from '../utils/quotaDimensions';

interface QuotaUsageCellProps {
  usage: bigint;
  limit: bigint;
  unit: string;
  label: string;
}

/** The one quota usage cell, so every table shows the same text and meter. */
const QuotaUsageCell = ({ usage, limit, unit, label }: QuotaUsageCellProps) => {
  const { t } = useTranslation();
  if (limit <= 0n) {
    return (
      <Content component="p">
        {t('{{used}} {{unit}} used — the limit is 0, so new usage is refused', {
          used: usage.toString(),
          unit: quotaUnitForValue(usage, unit),
        })}
      </Content>
    );
  }
  const percent = quotaPercent(usage, limit);
  return (
    <Stack>
      <StackItem>
        <Content component="p">
          {t('{{used}} / {{limit}} {{unit}}', {
            used: usage.toString(),
            limit: limit.toString(),
            unit: quotaUnitForValue(limit, unit),
          })}
        </Content>
      </StackItem>
      {percent !== undefined ? (
        <StackItem>
          <Progress
            value={percent}
            measureLocation={ProgressMeasureLocation.outside}
            size="sm"
            variant={quotaProgressVariant[quotaTone(usage, limit)]}
            aria-label={t('{{label}} usage', { label })}
          />
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default QuotaUsageCell;
