import { useState } from 'react';
import {
  Badge,
  Flex,
  FlexItem,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
  ToolbarFilter,
  ToolbarLabel,
} from '@patternfly/react-core';

export interface FilterOption<T extends string> {
  value: T;
  label: string | ToolbarLabel;
}

interface SingleSelectFilterProps<T extends string> {
  label: string;
  options: FilterOption<T>[];
  selected?: T;
  onSelect: (value: T) => void;
  onClear: () => void;
  /** Shows the "1" badge next to the label while a value is selected. Defaults to true. */
  showCount?: boolean;
}

const SingleSelectFilter = <T extends string>({
  label,
  options,
  selected,
  onSelect,
  onClear,
  showCount = true,
}: SingleSelectFilterProps<T>) => {
  const [isOpen, setIsOpen] = useState(false);

  const selectedOption = selected ? options.find((o) => o.value === selected) : undefined;
  const selectedLabel = selectedOption?.label;

  return (
    <ToolbarFilter
      categoryName={label}
      labels={selectedLabel ? [selectedLabel] : undefined}
      deleteLabel={() => {
        onClear();
      }}
    >
      <Select
        maxMenuHeight="300px"
        isOpen={isOpen}
        onOpenChange={setIsOpen}
        shouldFocusToggleOnSelect
        onSelect={(_event, value) => {
          if (value === undefined) {
            return;
          }
          onSelect(value as T);
          setIsOpen(false);
        }}
        toggle={(toggleRef) => (
          <MenuToggle
            ref={toggleRef}
            onClick={() => setIsOpen((open) => !open)}
            isExpanded={isOpen}
          >
            <Flex flexWrap={{ default: 'nowrap' }} gap={{ default: 'gapXs' }}>
              <FlexItem>{label}</FlexItem>
              {selected && showCount ? (
                <FlexItem>
                  <Badge isRead>1</Badge>
                </FlexItem>
              ) : null}
            </Flex>
          </MenuToggle>
        )}
      >
        <SelectList>
          {options.map((option) => (
            <SelectOption
              key={option.value}
              value={option.value}
              isSelected={selected === option.value}
            >
              {typeof option.label === 'string' ? option.label : option.label.node}
            </SelectOption>
          ))}
        </SelectList>
      </Select>
    </ToolbarFilter>
  );
};

export default SingleSelectFilter;
