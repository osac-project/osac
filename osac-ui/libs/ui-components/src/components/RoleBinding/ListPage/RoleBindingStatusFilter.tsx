import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  ROLE_BINDING_STATUS_FILTERS,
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

  const statusOptions = ROLE_BINDING_STATUS_FILTERS.map((value) => ({
    value,
    label: roleBindingStatusFilterLabel(value, t),
  }));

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
