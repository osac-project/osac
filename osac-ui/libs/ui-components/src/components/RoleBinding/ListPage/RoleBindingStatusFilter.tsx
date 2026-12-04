import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  type RoleBindingStatusFilter,
  roleBindingStatusFilterLabel,
} from './role-binding-list-filter';

interface RoleBindingStatusFilterProps {
  statusFilters: RoleBindingStatusFilter[];
  onToggle: (value: RoleBindingStatusFilter) => void;
  onClear: () => void;
}

const RoleBindingStatusFilter = ({
  statusFilters,
  onToggle,
  onClear,
}: RoleBindingStatusFilterProps) => {
  const { t } = useTranslation();

  const statusOptions: FilterOption<RoleBindingStatusFilter>[] = [
    { value: 'ready', label: roleBindingStatusFilterLabel('ready', t) },
    { value: 'pending', label: roleBindingStatusFilterLabel('pending', t) },
    { value: 'failed', label: roleBindingStatusFilterLabel('failed', t) },
  ];

  return (
    <MultiSelectFilter
      label={t('Status')}
      options={statusOptions}
      selected={statusFilters}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default RoleBindingStatusFilter;
