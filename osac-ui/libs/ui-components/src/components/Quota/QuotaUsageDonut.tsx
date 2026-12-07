import { ChartDonut } from '@patternfly/react-charts/victory';
import { Content } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { quotaPercent, quotaTone } from './quotaDimensions';

interface QuotaUsageDonutProps {
  usage: bigint;
  limit: bigint;
  label: string;
  size?: number;
}

const themeColor = {
  danger: 'red',
  warning: 'orange',
  success: 'green',
  info: 'blue',
} as const;

/**
 * Compact usage ring for one quota dimension. The pattern mirrors the other
 * quota meters: the same percentage and colour bands as the progress bars.
 */
const QuotaUsageDonut = ({ usage, limit, label, size = 96 }: QuotaUsageDonutProps) => {
  const { t } = useTranslation();
  const percent = quotaPercent(usage, limit);
  if (percent === undefined) {
    return (
      <Content component="p">
        {t('{{used}} {{unit}} used, no limit', { used: usage.toString(), unit: '' })}
      </Content>
    );
  }
  return (
    <ChartDonut
      ariaTitle={t('{{label}} usage', { label })}
      ariaDesc={t('{{used}} of {{limit}} used', {
        used: usage.toString(),
        limit: limit.toString(),
      })}
      data={[
        { x: t('Used'), y: percent },
        { x: t('Available'), y: 100 - percent },
      ]}
      labels={() => ''}
      title={`${percent}%`}
      subTitle={t('used')}
      width={size}
      height={size}
      innerRadius={(size / 2) * 0.62}
      themeColor={themeColor[quotaTone(usage, limit)]}
      constrainToVisibleArea
    />
  );
};

export default QuotaUsageDonut;
