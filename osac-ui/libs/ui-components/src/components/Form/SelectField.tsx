import {
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type Ref,
  useEffect,
  useMemo,
  useState,
} from 'react';
import {
  FormGroup,
  MenuToggle,
  type MenuToggleElement,
  Select,
  SelectList,
  SelectOption,
  type SelectProps,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { getVisibleFieldError } from './fieldError';
import { useShowFieldValidationErrors } from './FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from './FormFieldHelper';

export interface SelectFieldOption {
  value: string | number;
  label: string;
  isDisabled?: boolean;
  /** Rendered disabled but still reachable and announced, unlike a native disabled option. */
  isAriaDisabled?: boolean;
  description?: React.ReactNode;
}

export interface SelectFieldProps {
  name: string;
  label: string;
  fieldId: string;
  options: SelectFieldOption[];
  isRequired?: boolean;
  isDisabled?: boolean;
  isLoading?: boolean;
  placeholder?: string;
  loadingPlaceholder?: string;
  /** When true, commits the sole option to Formik once loading finishes and exactly one option exists. */
  autoSelectSingleOption?: boolean;
  helperText?: string;
  onSelect?: (value: string | number) => void;
  asFormGroup?: boolean;
  labelInfo?: ReactNode;
  popperProps?: SelectProps['popperProps'];
  isScrollable?: boolean;
  maxMenuHeight?: string;
}

export const SelectField = ({
  name,
  label,
  fieldId,
  options,
  isRequired = false,
  isDisabled = false,
  isLoading = false,
  placeholder = '',
  loadingPlaceholder = 'Loading...',
  autoSelectSingleOption = false,
  helperText,
  onSelect: onSelectProp,
  asFormGroup = true,
  labelInfo,
  popperProps,
  isScrollable,
  maxMenuHeight,
}: SelectFieldProps) => {
  const [field, meta, helpers] = useField<string | number>(name);
  const [isOpen, setIsOpen] = useState(false);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const validated = error ? 'error' : 'default';
  const helperDescribedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);
  const effectivePlaceholder = isLoading ? loadingPlaceholder : placeholder;
  const controlDisabled = isDisabled || isLoading;

  useEffect(() => {
    if (
      !autoSelectSingleOption ||
      isLoading ||
      isDisabled ||
      options.length !== 1 ||
      field.value !== ''
    ) {
      return;
    }
    const value = options[0].value;
    void helpers.setValue(value, false);
    onSelectProp?.(value);
  }, [autoSelectSingleOption, field.value, helpers, isDisabled, isLoading, onSelectProp, options]);

  const toggleLabel = useMemo(() => {
    return options.find(({ value }) => value === field.value)?.label ?? effectivePlaceholder;
  }, [effectivePlaceholder, field.value, options]);

  const onSelect = (_event: MouseEvent<Element> | undefined, value: string | number) => {
    helpers.setValue(value, true);
    void helpers.setTouched(true, false);
    onSelectProp?.(value);
    setIsOpen(false);
  };

  const onEscapeCapture = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key !== 'Escape' || !isOpen) {
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    setIsOpen(false);
    document.getElementById(fieldId)?.focus();
  };

  const toggle = (toggleRef: Ref<MenuToggleElement>) => (
    <MenuToggle
      ref={toggleRef}
      id={fieldId}
      onClick={() => setIsOpen((wasOpen) => !wasOpen)}
      onKeyDownCapture={onEscapeCapture}
      isExpanded={isOpen}
      isDisabled={controlDisabled}
      isFullWidth
      status={validated === 'error' ? 'danger' : undefined}
      aria-invalid={error ? true : undefined}
      aria-describedby={helperDescribedBy}
      aria-busy={isLoading || undefined}
    >
      {toggleLabel}
    </MenuToggle>
  );

  const select = (
    <>
      <Select
        id={`${fieldId}-select`}
        isOpen={isOpen}
        selected={field.value}
        onSelect={onSelect}
        onOpenChange={setIsOpen}
        toggle={toggle}
        shouldFocusToggleOnSelect
        popperProps={popperProps}
        isScrollable={isScrollable}
        maxMenuHeight={maxMenuHeight}
        onKeyDownCapture={onEscapeCapture}
        aria-label={label}
      >
        <SelectList>
          {options.map((option) => (
            <SelectOption
              key={option.value}
              value={option.value}
              isDisabled={option.isDisabled}
              isAriaDisabled={option.isAriaDisabled}
              description={option.description}
            >
              {option.label}
            </SelectOption>
          ))}
        </SelectList>
      </Select>
      <FormFieldHelper error={error} description={helperText} fieldId={fieldId} />
    </>
  );

  return asFormGroup ? (
    <FormGroup label={label} fieldId={fieldId} isRequired={isRequired} labelInfo={labelInfo}>
      {select}
    </FormGroup>
  ) : (
    select
  );
};
