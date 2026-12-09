import { FormGroup } from '@patternfly/react-core';
import { TypeaheadSelect, type TypeaheadSelectOption } from '@patternfly/react-templates';
import { useField } from 'formik';

import { getVisibleFieldError } from '@osac/ui-components/components/Form/fieldError';
import { useShowFieldValidationErrors } from '@osac/ui-components/components/Form/FieldValidationContext';
import {
  FormFieldHelper,
  getFormFieldHelperDescribedBy,
} from '@osac/ui-components/components/Form/FormFieldHelper';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { QuotaDimensionInfo } from '../utils/quotaDimensions';

interface QuotaDimensionFieldProps {
  name?: string;
  label: string;
  fieldId: string;
  options: readonly QuotaDimensionInfo[];
  isDisabled?: boolean;
  helperText?: string;
}

/**
 * One typeahead for a known dimension or a free-form backend id. The backend
 * does not publish a closed enum, so unknown GPU, storage-tier and bare-metal
 * ids must still be enterable.
 */
const QuotaDimensionField = ({
  name = 'dimension',
  label,
  fieldId,
  options,
  isDisabled = false,
  helperText,
}: QuotaDimensionFieldProps) => {
  const { t } = useTranslation();
  const [field, meta, helpers] = useField<string>(name);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const describedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);

  const typeaheadOptions: TypeaheadSelectOption[] = options.map((option) => ({
    value: option.id,
    content: `${option.label} (${option.unit})`,
    selected: option.id === field.value,
  }));

  return (
    <FormGroup label={label} fieldId={fieldId} isRequired>
      <TypeaheadSelect
        id={`${fieldId}-select`}
        initialOptions={typeaheadOptions}
        isCreatable
        createOptionMessage={(value) => t('Use "{{value}}"', { value })}
        placeholder={t('Select or type a dimension')}
        isDisabled={isDisabled}
        onSelect={(_event, value) => {
          void helpers.setValue(String(value), true);
          void helpers.setTouched(true, false);
        }}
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

export default QuotaDimensionField;
