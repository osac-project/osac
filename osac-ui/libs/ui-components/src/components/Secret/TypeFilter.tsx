import { useMemo } from 'react';

import { SecretType } from '@osac/types';
import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { SecretTypeFilterValue, type TypeFilterValue, getSecretType } from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TypeFilterProps {
  typeFilter: TypeFilterValue[];
  onToggle: (value: TypeFilterValue) => void;
  onClear: () => void;
}

const TypeFilter = ({ typeFilter, onClear, onToggle }: TypeFilterProps) => {
  const { t } = useTranslation();

  const typeFilterOptions: FilterOption<SecretTypeFilterValue>[] = useMemo(() => {
    const secretTypes = getSecretType(t);
    return [
      { value: 'kubeconfig', label: secretTypes[SecretType.KUBECONFIG] },
      { value: 'opaque', label: secretTypes[SecretType.OPAQUE] },
      { value: 'pullsecret', label: secretTypes[SecretType.PULL_SECRET] },
      { value: 'sshpublickey', label: secretTypes[SecretType.SSH_PUBLIC_KEY] },
      { value: 'userdata', label: secretTypes[SecretType.USER_DATA] },
      { value: 'value', label: secretTypes[SecretType.VALUE] },
    ];
  }, [t]);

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
