import { FormGroup } from '@patternfly/react-core';
import { TypeaheadSelect, type TypeaheadSelectOption } from '@patternfly/react-templates';
import { useField } from 'formik';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { getVisibleFieldError } from '../fieldError';
import { useShowFieldValidationErrors } from '../FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from '../FormFieldHelper';
import { useTrimmedInput } from '../useTrimmedInput';

export interface TypeaheadFieldOption {
  value: string;
  label: string;
}

interface TypeaheadFieldProps {
  name: string;
  label: string;
  fieldId: string;
  options: readonly TypeaheadFieldOption[];
  isRequired?: boolean;
  isDisabled?: boolean;
  isCreatable?: boolean;
  helperText?: string;
  placeholder?: string;
}

/** A Formik typeahead that accepts a listed value or a free-form string. */
const TypeaheadField = ({
  name,
  label,
  fieldId,
  options,
  isRequired = false,
  isDisabled = false,
  isCreatable = false,
  helperText,
  placeholder,
}: TypeaheadFieldProps) => {
  const { t } = useTranslation();
  const [field, meta, helpers] = useField<string>(name);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const describedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);
  const trimmedInput = useTrimmedInput(field.value, (value) => {
    void helpers.setValue(value, true);
  });

  const typeaheadOptions: TypeaheadSelectOption[] = options.map((option) => ({
    value: option.value,
    content: option.label,
    selected: option.value === field.value,
  }));

  return (
    <FormGroup label={label} fieldId={fieldId} isRequired={isRequired}>
      <TypeaheadSelect
        id={`${fieldId}-select`}
        initialOptions={typeaheadOptions}
        isCreatable={isCreatable}
        createOptionMessage={(value) => t('Use "{{value}}"', { value })}
        placeholder={placeholder ?? t('Select or type a value')}
        isDisabled={isDisabled}
        onSelect={(_event, value) => {
          trimmedInput.onChange(String(value));
          void helpers.setTouched(true, false);
        }}
        onInputChange={(value) => trimmedInput.onChange(value)}
        onClearSelection={() => {
          void helpers.setValue('', true);
          void helpers.setTouched(true, false);
        }}
        toggleProps={{
          id: fieldId,
          'aria-label': label,
          isFullWidth: true,
          isDisabled,
          status: error ? 'danger' : undefined,
          'aria-invalid': error ? true : undefined,
          'aria-describedby': describedBy,
        }}
      />
      <FormFieldHelper error={error} description={helperText} fieldId={fieldId} />
    </FormGroup>
  );
};

export default TypeaheadField;
