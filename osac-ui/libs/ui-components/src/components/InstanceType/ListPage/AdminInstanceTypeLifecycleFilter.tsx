import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  type AdminInstanceTypeLifecycleFilter,
  adminInstanceTypeLifecycleFilterLabel,
  lifecycleFilterValues,
} from './admin-instance-type-list-filter';

interface AdminInstanceTypeLifecycleFilterProps {
  lifecycleFilters: AdminInstanceTypeLifecycleFilter[];
  onToggle: (value: AdminInstanceTypeLifecycleFilter) => void;
  onClear: () => void;
}

const AdminInstanceTypeLifecycleFilter = ({
  lifecycleFilters,
  onToggle,
  onClear,
}: AdminInstanceTypeLifecycleFilterProps) => {
  const { t } = useTranslation();

  const stateOptions: FilterOption<lifecycleFilterValues>[] = [
    { value: 'active', label: adminInstanceTypeLifecycleFilterLabel('active', t) },
    { value: 'deprecated', label: adminInstanceTypeLifecycleFilterLabel('deprecated', t) },
    { value: 'obsolete', label: adminInstanceTypeLifecycleFilterLabel('obsolete', t) },
  ];

  return (
    <MultiSelectFilter
      label={t('Lifecycle state')}
      options={stateOptions}
      selected={lifecycleFilters}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default AdminInstanceTypeLifecycleFilter;
