import { Button, Flex, FormGroup, Stack, TextInput } from '@patternfly/react-core';
import MinusIcon from '@patternfly/react-icons/dist/esm/icons/minus-icon';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { useField } from 'formik';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { INT64_MAX, INT64_MIN } from '@osac/ui-components/validation/number';

import { getVisibleFieldError } from '../fieldError';
import { useShowFieldValidationErrors } from '../FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from '../FormFieldHelper';
import { useTrimmedInput } from '../useTrimmedInput';
import { INVALID_NUMBER_INPUT_KEYS, NON_NEGATIVE_NUMBER_INPUT_PATTERN, parseBigInt } from './utils';

interface BigIntStepperFieldProps {
  name: string;
  label: string;
  fieldId: string;
  isRequired?: boolean;
  isDisabled?: boolean;
  helperText?: string;
  placeholder?: string;
  /** Inclusive lower bound for the value and the minus button clamp. */
  min?: bigint;
  /** Inclusive upper bound for the value and the plus button clamp. */
  max?: bigint;
  asFormGroup?: boolean;
  labelInfo?: React.ReactNode;
}

const clamp = (value: bigint, min: bigint, max: bigint): bigint => {
  if (value < min) {
    return min;
  }
  if (value > max) {
    return max;
  }
  return value;
};

/**
 * A bigint-safe numeric input with minus/plus buttons. Quota limits are
 * int64, so every step and clamp is BigInt arithmetic and the value never
 * passes through Number. Out-of-range input parses but fails validation
 * (see bigIntSchema), so the field error surfaces like any other.
 */
const BigIntStepperField = ({
  name,
  label,
  fieldId,
  isRequired = false,
  isDisabled = false,
  helperText,
  placeholder,
  min = 0n,
  max = INT64_MAX,
  asFormGroup = true,
  labelInfo,
}: BigIntStepperFieldProps) => {
  const { t } = useTranslation();
  const lower = min < INT64_MIN ? INT64_MIN : min;
  const upper = max > INT64_MAX ? INT64_MAX : max;
  const [field, meta, helpers] = useField<bigint | undefined>(name);
  const trimmedInput = useTrimmedInput(field.value?.toString(), (value) => {
    void helpers.setValue(value === '' ? undefined : parseBigInt(value));
  });
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const validated = error ? 'error' : 'default';
  const helperDescribedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);
  const value = field.value;
  const stepFrom = value ?? clamp(0n, lower, upper);
  const canDecrease = !isDisabled && stepFrom > lower;
  const canIncrease = !isDisabled && stepFrom < upper;

  const step = (delta: bigint) => {
    void helpers.setValue(clamp(stepFrom + delta, lower, upper));
  };

  const content = (
    <Stack>
      <Flex spaceItems={{ default: 'spaceItemsSm' }} alignItems={{ default: 'alignItemsCenter' }}>
        <Button
          variant="control"
          isDisabled={!canDecrease}
          onClick={() => step(-1n)}
          aria-label={t('Decrease value')}
        >
          <MinusIcon aria-hidden />
        </Button>
        <TextInput
          id={fieldId}
          name={name}
          type="text"
          inputMode="numeric"
          value={trimmedInput.value}
          placeholder={placeholder}
          onKeyDown={(event) => {
            if (INVALID_NUMBER_INPUT_KEYS.has(event.key)) {
              event.preventDefault();
            }
          }}
          onChange={(event, value) => {
            if (!NON_NEGATIVE_NUMBER_INPUT_PATTERN.test(value)) {
              event.currentTarget.value = trimmedInput.value;
              return;
            }
            trimmedInput.onChange(value);
          }}
          onBlur={(event) => {
            field.onBlur(event);
            trimmedInput.onBlur();
          }}
          isDisabled={isDisabled}
          validated={validated}
          aria-label={label}
          aria-invalid={error ? true : undefined}
          aria-describedby={helperDescribedBy}
        />
        <Button
          variant="control"
          isDisabled={!canIncrease}
          onClick={() => step(1n)}
          aria-label={t('Increase value')}
        >
          <PlusIcon aria-hidden />
        </Button>
      </Flex>
      <FormFieldHelper error={error} description={helperText} fieldId={fieldId} />
    </Stack>
  );

  return asFormGroup ? (
    <FormGroup label={label} fieldId={fieldId} isRequired={isRequired} labelInfo={labelInfo}>
      {content}
    </FormGroup>
  ) : (
    content
  );
};

export default BigIntStepperField;
