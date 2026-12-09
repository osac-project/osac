import { useMemo, useState } from 'react';
import { MenuToggle, Select, SelectList, SelectOption, ToolbarItem } from '@patternfly/react-core';

import {
  TENANT_STATUS_FILTER_VALUES,
  type TenantStatusFilterValue,
  getTenantStatusLabels,
  isTenantStatusFilterValue,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantStateFilterProps {
  statusFilters: TenantStatusFilterValue[];
  onToggle: (value: TenantStatusFilterValue) => void;
}

const TenantStateFilter = ({ statusFilters, onToggle }: TenantStateFilterProps) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const statusLabels = useMemo(() => getTenantStatusLabels(t), [t]);

  const toggleLabel =
    statusFilters.length === 0
      ? t('All statuses')
      : statusFilters.map((value) => statusLabels[value]).join(', ');

  return (
    <ToolbarItem>
      <Select
        isOpen={isOpen}
        onOpenChange={() => setIsOpen((open) => !open)}
        onSelect={(_event, value) => {
          if (typeof value === 'string' && isTenantStatusFilterValue(value)) {
            onToggle(value);
          }
        }}
        toggle={(toggleRef) => (
          <MenuToggle
            ref={toggleRef}
            onClick={() => setIsOpen((open) => !open)}
            isExpanded={isOpen}
          >
            {toggleLabel}
          </MenuToggle>
        )}
        shouldFocusToggleOnSelect
      >
        <SelectList>
          {TENANT_STATUS_FILTER_VALUES.map((value) => (
            <SelectOption
              key={value}
              value={value}
              hasCheckbox
              isSelected={statusFilters.includes(value)}
            >
              {statusLabels[value]}
            </SelectOption>
          ))}
        </SelectList>
      </Select>
    </ToolbarItem>
  );
};

export default TenantStateFilter;
