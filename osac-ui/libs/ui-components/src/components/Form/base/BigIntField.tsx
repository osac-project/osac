import { useEffect, useRef } from 'react';
import { Button, FormGroup, InputGroup, Stack, TextInput } from '@patternfly/react-core';
import MinusIcon from '@patternfly/react-icons/dist/esm/icons/minus-icon';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { useField } from 'formik';

import { getVisibleFieldError } from '../fieldError';
import { useShowFieldValidationErrors } from '../FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from '../FormFieldHelper';
import { useTrimmedInput } from '../useTrimmedInput';
import {
  INVALID_NUMBER_INPUT_KEYS,
  INVALID_SIGNED_INTEGER_KEYS,
  NON_NEGATIVE_NUMBER_INPUT_PATTERN,
  SIGNED_INTEGER_INPUT_PATTERN,
} from './utils';

interface BigIntStepper {
  decrementAriaLabel: string;
  incrementAriaLabel: string;
  minValue?: bigint;
}

interface BigIntFieldProps {
  name: string;
  label: string;
  fieldId: string;
  isRequired?: boolean;
  isDisabled?: boolean;
  helperText?: string;
  placeholder?: string;
  asFormGroup?: boolean;
  labelInfo?: React.ReactNode;
  stepper?: BigIntStepper;
}

const parseBigInt = (value: string): bigint | undefined =>
  /^-?\d+$/.test(value) ? BigInt(value) : undefined;

const BigIntField = ({
  name,
  label,
  fieldId,
  isRequired = false,
  isDisabled = false,
  helperText,
  placeholder,
  asFormGroup = true,
  labelInfo,
  stepper,
}: BigIntFieldProps) => {
  const [field, meta, helpers] = useField<bigint | undefined>(name);
  const inputRef = useRef<HTMLInputElement>(null);
  const trimmedInput = useTrimmedInput(
    field.value?.toString(),
    (value) => {
      void helpers.setValue(parseBigInt(value));
    },
    { preserveDraft: stepper !== undefined },
  );
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const validated = error ? 'error' : 'default';
  const helperDescribedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);

  const hasStepper = stepper !== undefined;
  useEffect(() => {
    if (hasStepper) {
      inputRef.current?.select();
    }
    // Mount-time select: the field opens with its value highlighted, so the
    // first keystroke replaces it.
  }, [hasStepper]);

  const stepBy = (delta: bigint) => {
    trimmedInput.onBlur();
    void helpers.setTouched(true, false);
    void helpers.setValue((field.value ?? 0n) + delta, true);
  };

  const decrementDisabled =
    isDisabled || (stepper?.minValue !== undefined && (field.value ?? 0n) <= stepper.minValue);

  const textInput = (
    <TextInput
      id={fieldId}
      name={name}
      type="text"
      inputMode={stepper ? 'text' : 'numeric'}
      ref={inputRef}
      value={trimmedInput.value}
      placeholder={placeholder}
      onKeyDown={(event) => {
        const invalidKeys = stepper ? INVALID_SIGNED_INTEGER_KEYS : INVALID_NUMBER_INPUT_KEYS;
        if (invalidKeys.has(event.key)) {
          event.preventDefault();
        }
      }}
      onChange={(event, value) => {
        const pattern = stepper ? SIGNED_INTEGER_INPUT_PATTERN : NON_NEGATIVE_NUMBER_INPUT_PATTERN;
        if (!pattern.test(value)) {
          event.currentTarget.value = trimmedInput.value;
          return;
        }
        trimmedInput.onChange(value);
      }}
      onFocus={() => {
        if (stepper) {
          inputRef.current?.select();
        }
      }}
      onClick={(event) => {
        if (stepper) {
          // Keep the whole value selected so a keystroke replaces it.
          event.currentTarget.select();
        }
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
  );

  const content = (
    <Stack>
      {stepper ? (
        <InputGroup>
          <Button
            type="button"
            variant="control"
            onClick={() => stepBy(-1n)}
            isDisabled={decrementDisabled}
            aria-label={stepper.decrementAriaLabel}
          >
            <MinusIcon className="pf-v6-u-font-size-xs" />
          </Button>
          {textInput}
          <Button
            type="button"
            variant="control"
            onClick={() => stepBy(1n)}
            isDisabled={isDisabled}
            aria-label={stepper.incrementAriaLabel}
          >
            <PlusIcon className="pf-v6-u-font-size-xs" />
          </Button>
        </InputGroup>
      ) : (
        textInput
      )}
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

export default BigIntField;
