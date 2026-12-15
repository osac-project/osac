import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  TYPE_FILTER_TO_ENUM,
  TYPE_FILTER_VALUES,
  type TypeFilterValue,
  getSecretType,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TypeFilterProps {
  typeFilter: TypeFilterValue[];
  onToggle: (value: TypeFilterValue) => void;
  onClear: () => void;
}

const TypeFilter = ({ typeFilter, onClear, onToggle }: TypeFilterProps) => {
  const { t } = useTranslation();

  const secretTypes = useMemo(() => getSecretType(t), [t]);
  const typeFilterOptions = TYPE_FILTER_VALUES.map((value) => ({
    value,
    label: secretTypes[TYPE_FILTER_TO_ENUM[value]],
  }));

  return (
    <MultiSelectFilter
      label={t('Type')}
      options={typeFilterOptions}
      selected={typeFilter}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default TypeFilter;
