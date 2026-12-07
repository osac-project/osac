import { BillingRateMatchOperator } from '@osac/types/private';
import type { ProviderRateCardItemResourceCondition } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';

interface ProviderRateConditionsProps {
  dimension: string;
  conditions: readonly ProviderRateCardItemResourceCondition[];
}

const ProviderRateConditions = ({ dimension, conditions }: ProviderRateConditionsProps) => {
  const { t } = useTranslation();

  if (conditions.length === 0) {
    return <span>{t('All configurations: {{dimension}}', { dimension })}</span>;
  }

  return (
    <ul>
      {conditions.map((condition, index) => (
        <li key={`${condition.dimension}:${condition.operator}:${condition.value}:${index}`}>
          {condition.operator === BillingRateMatchOperator.ANY
            ? `${condition.dimension} ${t('Any')}`
            : `${condition.dimension} = ${condition.value}`}
        </li>
      ))}
    </ul>
  );
};

export default ProviderRateConditions;
