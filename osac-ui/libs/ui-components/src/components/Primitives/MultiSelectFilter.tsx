import { ReactNode, useState } from 'react';
import {
  Alert,
  Badge,
  Bullseye,
  Flex,
  FlexItem,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  Spinner,
  ToolbarFilter,
  ToolbarLabel,
} from '@patternfly/react-core';

import { getErrorMessage } from '@osac/ui-components/utils/error';

export interface FilterOption<T extends string> {
  value: T;
  label: string | ToolbarLabel;
  chipLabel?: string;
  isDisabled?: boolean;
}

interface MultiSelectFilterProps<T extends string> {
  label: string;
  toggleIcon?: ReactNode;
  options: FilterOption<T>[];
  selected: T[];
  onToggle: (value: T) => void;
  onClear: () => void;
  isLoading?: unknown;
  error?: unknown;
  errorTitle?: string;
  maxMenuHeight?: string;
  isDisabled?: boolean;
}
const chipLabelForOption = <T extends string>(option: FilterOption<T>) => {
  if (option.chipLabel) {
    return option.chipLabel;
  }
  return typeof option.label === 'string' ? option.label : option.label.node;
};

const MultiSelectFilter = <T extends string>({
  label,
  toggleIcon,
  options,
  selected,
  onToggle,
  onClear,
  isLoading = false,
  error = null,
  errorTitle,
  maxMenuHeight = '25rem',
  isDisabled = false,
}: MultiSelectFilterProps<T>) => {
  const [isOpen, setIsOpen] = useState(false);

  return (
    <ToolbarFilter
      categoryName={label}
      labels={selected.map((value) => {
        const option = options.find((o) => o.value === value);
        return {
          key: value,
          node: option ? chipLabelForOption(option) : value,
        };
      })}
      deleteLabel={(_category, value) => {
        if (typeof value === 'string') {
          onToggle(value as T);
          return;
        }
        onToggle(value.key as T);
      }}
      deleteLabelGroup={onClear}
    >
      <Select
        maxMenuHeight={maxMenuHeight}
        role="menu"
        isOpen={isOpen}
        onOpenChange={setIsOpen}
        onSelect={(_event, value) => {
          if (value === undefined) {
            return;
          }
          onToggle(value as T);
        }}
        toggle={(toggleRef) => (
          <MenuToggle
            ref={toggleRef}
            onClick={() => setIsOpen((open) => !open)}
            isExpanded={isOpen}
            icon={toggleIcon}
            isDisabled={isDisabled}
          >
            <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
              <FlexItem>{label}</FlexItem>
              {selected.length > 0 ? (
                <FlexItem>
                  <Badge isRead>{selected.length}</Badge>
                </FlexItem>
              ) : null}
            </Flex>
          </MenuToggle>
        )}
      >
        {isLoading ? (
          <Bullseye className="pf-v6-u-m-sm">
            <Spinner size="md" />
          </Bullseye>
        ) : error !== null ? (
          <Alert isInline variant="danger" title={errorTitle} className="pf-v6-u-my-sm">
            {error && getErrorMessage(error)}
          </Alert>
        ) : (
          <SelectList>
            {options.map((option) => (
              <SelectOption
                key={option.value}
                value={option.value}
                hasCheckbox
                isSelected={selected.includes(option.value)}
                isDisabled={option.isDisabled}
              >
                {typeof option.label === 'string' ? option.label : option.label.node}
              </SelectOption>
            ))}
          </SelectList>
        )}
      </Select>
    </ToolbarFilter>
  );
};

export default MultiSelectFilter;
