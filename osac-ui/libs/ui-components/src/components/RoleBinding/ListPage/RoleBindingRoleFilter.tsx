import { useMemo } from 'react';

import type { Role } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface RoleBindingRoleFilterProps {
  roles: readonly Role[];
  roleFilters: string[];
  onToggle: (roleId: string) => void;
  onClear: () => void;
  isLoading: boolean;
  loadError?: unknown;
}

const roleLabel = (role: Role): string =>
  role.spec?.title?.trim() || role.metadata?.name?.trim() || role.id;

const RoleBindingRoleFilter = ({
  roles,
  roleFilters,
  onToggle,
  onClear,
  isLoading,
  loadError,
}: RoleBindingRoleFilterProps) => {
  const { t } = useTranslation();

  const roleOptions = useMemo(() => {
    const options = roles.map((role) => ({ value: role.id, label: roleLabel(role) }));
    return options.sort((left, right) => left.label.localeCompare(right.label));
  }, [roles]);

  return (
    <MultiSelectFilter
      label={t('Roles')}
      options={roleOptions}
      selected={roleFilters}
      onToggle={onToggle}
      onClear={onClear}
      isLoading={isLoading}
      error={loadError}
    />
  );
};

export default RoleBindingRoleFilter;
