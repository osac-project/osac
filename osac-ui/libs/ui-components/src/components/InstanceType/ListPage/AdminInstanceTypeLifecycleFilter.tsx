import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  ADMIN_INSTANCE_TYPE_LIFECYCLE_FILTERS,
  type AdminInstanceTypeLifecycleFilter,
  adminInstanceTypeLifecycleFilterLabel,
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

  const stateOptions = ADMIN_INSTANCE_TYPE_LIFECYCLE_FILTERS.map((value) => ({
    value,
    label: adminInstanceTypeLifecycleFilterLabel(value, t),
  }));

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
