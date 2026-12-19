import { Label } from '@patternfly/react-core';

import { useTranslation } from '../../hooks/useTranslation';

export type SpendValueSource = 'provider' | 'derived';

interface SpendValueSourceLabelProps {
  source: SpendValueSource;
}

const SpendValueSourceLabel = ({ source }: SpendValueSourceLabelProps) => {
  const { t } = useTranslation();
  const provider = source === 'provider';

  return (
    <Label isCompact color={provider ? 'blue' : 'grey'}>
      {provider ? t('Provider') : t('Derived')}
    </Label>
  );
};

export default SpendValueSourceLabel;
