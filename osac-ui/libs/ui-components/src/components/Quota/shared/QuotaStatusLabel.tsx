import { Label } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { quotaStatusLabel, quotaTone, quotaToneColor } from '../utils/quotaDimensions';

interface QuotaStatusLabelProps {
  usage: bigint;
  limit: bigint;
}

/** One status chip for every quota table, so the bands and labels cannot drift. */
const QuotaStatusLabel = ({ usage, limit }: QuotaStatusLabelProps) => {
  const { t } = useTranslation();
  return (
    <Label color={quotaToneColor[quotaTone(usage, limit)]} isCompact>
      {quotaStatusLabel(t, usage, limit)}
    </Label>
  );
};

export default QuotaStatusLabel;
