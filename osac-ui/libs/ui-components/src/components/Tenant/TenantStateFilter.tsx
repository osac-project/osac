import { useMemo, useState } from 'react';
import {
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  ToolbarFilter,
} from '@patternfly/react-core';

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
  onClear: () => void;
}

const TenantStateFilter = ({ statusFilters, onToggle, onClear }: TenantStateFilterProps) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const statusLabels = useMemo(() => getTenantStatusLabels(t), [t]);

  const toggleLabel =
    statusFilters.length === 0
      ? t('All statuses')
      : statusFilters.map((value) => statusLabels[value]).join(', ');

  return (
    <ToolbarFilter
      categoryName={t('Status')}
      labels={statusFilters.map((value) => ({ key: value, node: statusLabels[value] }))}
      deleteLabel={(_category, label) => {
        onToggle(
          typeof label === 'string'
            ? (label as TenantStatusFilterValue)
            : (label.key as TenantStatusFilterValue),
        );
      }}
      deleteLabelGroup={onClear}
    >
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
    </ToolbarFilter>
  );
};

export default TenantStateFilter;
