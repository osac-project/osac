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
  description?: React.ReactNode;
}

export interface SelectFieldProps {
  name: string;
  label: string;
  fieldId: string;
  options: SelectFieldOption[];
  /** Shows a selection while leaving the Formik field value to the caller. */
  selectedValue?: string | number;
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
}

export const SelectField = ({
  name,
  label,
  fieldId,
  options,
  selectedValue: selectedValueProp,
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
    if (selectedValueProp === undefined) {
      void helpers.setValue(options[0].value, false);
    }
    onSelectProp?.(options[0].value);
  }, [
    autoSelectSingleOption,
    field.value,
    helpers,
    isDisabled,
    isLoading,
    onSelectProp,
    options,
    selectedValueProp,
  ]);

  const toggleLabel = useMemo(() => {
    const value = selectedValueProp ?? field.value;
    return (
      options.find(({ value: optionValue }) => optionValue === value)?.label ?? effectivePlaceholder
    );
  }, [effectivePlaceholder, field.value, options, selectedValueProp]);

  const onSelect = (_event: MouseEvent<Element> | undefined, value: string | number) => {
    if (selectedValueProp === undefined) {
      helpers.setValue(value, true);
    }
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
        selected={selectedValueProp ?? field.value}
        onSelect={onSelect}
        onOpenChange={setIsOpen}
        toggle={toggle}
        shouldFocusToggleOnSelect
        popperProps={popperProps}
        onKeyDownCapture={onEscapeCapture}
        aria-label={label}
      >
        <SelectList>
          {options.map((option) => (
            <SelectOption
              key={option.value}
              value={option.value}
              isDisabled={option.isDisabled}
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
