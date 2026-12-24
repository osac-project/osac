import { BillingRateMatchOperator } from '@osac/types/private';
import type { ProviderRateCardItemResourceCondition } from '@osac/types/private';

import { useTranslation } from '../../hooks/useTranslation';

interface ProviderRateConditionsProps {
  conditions: readonly ProviderRateCardItemResourceCondition[];
}

const ProviderRateConditions = ({ conditions }: ProviderRateConditionsProps) => {
  const { t } = useTranslation();

  return conditions.length === 0 ? (
    <span>{t('All configurations')}</span>
  ) : (
    <span>
      {conditions
        .map((condition) =>
          condition.operator === BillingRateMatchOperator.ANY
            ? `${condition.dimension} ${t('Any')}`
            : `${condition.dimension} = ${condition.value}`,
        )
        .join(', ')}
    </span>
  );
};

export default ProviderRateConditions;
