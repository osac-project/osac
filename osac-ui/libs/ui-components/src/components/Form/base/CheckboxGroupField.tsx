import { type ReactNode } from 'react';
import { Checkbox, FormGroup, Stack } from '@patternfly/react-core';
import { useField } from 'formik';

import { getVisibleFieldError } from '../fieldError';
import { useShowFieldValidationErrors } from '../FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from '../FormFieldHelper';

export interface CheckboxGroupFieldProps<T> {
  name: string;
  label: string;
  fieldId: string;
  options: { value: T; label: ReactNode }[];
  isRequired?: boolean;
  helperText?: string;
  /** Keeps the stored array deterministic; callers sort when order matters. */
  sort?: (a: T, b: T) => number;
}

const CheckboxGroupField = <T extends string | number>({
  name,
  label,
  fieldId,
  options,
  isRequired = false,
  helperText,
  sort,
}: CheckboxGroupFieldProps<T>) => {
  const [field, meta, helpers] = useField<T[]>(name);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const helperDescribedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);

  const toggle = (value: T, checked: boolean) => {
    const next = checked ? [...field.value, value] : field.value.filter((v) => v !== value);
    if (sort) {
      next.sort(sort);
    }
    void helpers.setValue(next);
  };

  return (
    <FormGroup label={label} fieldId={fieldId} isRequired={isRequired} role="group">
      <Stack hasGutter>
        {options.map((option) => (
          <Checkbox
            key={String(option.value)}
            id={`${fieldId}-${String(option.value)}`}
            name={name}
            label={option.label}
            isChecked={field.value.includes(option.value)}
            onChange={(_event, checked) => toggle(option.value, checked)}
            aria-describedby={helperDescribedBy}
          />
        ))}
      </Stack>
      <FormFieldHelper error={error} description={helperText} fieldId={fieldId} />
    </FormGroup>
  );
};

export default CheckboxGroupField;
