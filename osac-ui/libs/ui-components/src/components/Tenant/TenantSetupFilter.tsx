import { useMemo, useState } from 'react';
import {
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  ToolbarFilter,
} from '@patternfly/react-core';

import {
  TENANT_SETUP_FILTER_VALUES,
  type TenantSetupFilterValue,
  getTenantSetupLabels,
  isTenantSetupFilterValue,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantSetupFilterProps {
  setupFilters: TenantSetupFilterValue[];
  onToggle: (value: TenantSetupFilterValue) => void;
  onClear: () => void;
  showBillingOption: boolean;
  isBillingOptionDisabled: boolean;
}

const TenantSetupFilter = ({
  setupFilters,
  onToggle,
  onClear,
  showBillingOption,
  isBillingOptionDisabled,
}: TenantSetupFilterProps) => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const setupLabels = useMemo(() => getTenantSetupLabels(t), [t]);
  const options = showBillingOption
    ? TENANT_SETUP_FILTER_VALUES
    : TENANT_SETUP_FILTER_VALUES.filter((value) => value !== 'needs-billing');

  const toggleLabel =
    setupFilters.length === 0
      ? t('All setup states')
      : setupFilters.map((value) => setupLabels[value]).join(', ');

  return (
    <ToolbarFilter
      categoryName={t('Setup')}
      labels={setupFilters.map((value) => ({ key: value, node: setupLabels[value] }))}
      deleteLabel={(_category, label) => {
        onToggle(
          typeof label === 'string'
            ? (label as TenantSetupFilterValue)
            : (label.key as TenantSetupFilterValue),
        );
      }}
      deleteLabelGroup={onClear}
    >
      <Select
        isOpen={isOpen}
        onOpenChange={() => setIsOpen((open) => !open)}
        onSelect={(_event, value) => {
          if (typeof value === 'string' && isTenantSetupFilterValue(value)) {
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
          {options.map((value) => (
            <SelectOption
              key={value}
              value={value}
              hasCheckbox
              isSelected={setupFilters.includes(value)}
              isDisabled={value === 'needs-billing' && isBillingOptionDisabled}
              description={
                value === 'needs-billing' && isBillingOptionDisabled ? t('Loading...') : undefined
              }
            >
              {setupLabels[value]}
            </SelectOption>
          ))}
        </SelectList>
      </Select>
    </ToolbarFilter>
  );
};

export default TenantSetupFilter;
