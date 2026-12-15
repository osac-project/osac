import { useEffect, useRef, useState } from 'react';
import { Button, FormGroup, InputGroup, Stack, TextInput } from '@patternfly/react-core';
import MinusIcon from '@patternfly/react-icons/dist/esm/icons/minus-icon';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { useField } from 'formik';

import { getVisibleFieldError } from '../fieldError';
import { useShowFieldValidationErrors } from '../FieldValidationContext';
import { FormFieldHelper, getFormFieldHelperDescribedBy } from '../FormFieldHelper';

const SIGNED_INTEGER_PATTERN = /^\s*-?\d*\s*$/;
const INVALID_SIGNED_INTEGER_KEYS = new Set(['.', ',', 'e', 'E', '+']);

interface StepperBigIntFieldProps {
  name: string;
  label: string;
  fieldId: string;
  isRequired?: boolean;
  isDisabled?: boolean;
  helperText?: string;
  placeholder?: string;
  /** Step applied by the - and + buttons. */
  step?: bigint;
  decrementAriaLabel?: string;
  incrementAriaLabel?: string;
  asFormGroup?: boolean;
  labelInfo?: React.ReactNode;
}

const parseSignedBigInt = (value: string): bigint | undefined =>
  /^-?\d+$/.test(value.trim()) ? BigInt(value.trim()) : undefined;

/**
 * A signed whole-number field with - and + steppers on each side of a free
 * text input. The text is selected on focus, so typing replaces the current
 * value. Negatives are allowed; bounds belong in the Formik validation
 * schema of the caller.
 */
const StepperBigIntField = ({
  name,
  label,
  fieldId,
  isRequired = false,
  isDisabled = false,
  helperText,
  placeholder,
  step = 1n,
  decrementAriaLabel,
  incrementAriaLabel,
  asFormGroup = true,
  labelInfo,
}: StepperBigIntFieldProps) => {
  const [field, meta, helpers] = useField<bigint | undefined>(name);
  const inputRef = useRef<HTMLInputElement>(null);
  // The draft keeps the intermediate text (an empty field or a lone '-')
  // visible while the Formik value is already a parsed bigint or undefined.
  const [draft, setDraft] = useState<string>();
  const draftValue = draft ?? field.value?.toString() ?? '';
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  const validated = error ? 'error' : 'default';
  const helperDescribedBy = getFormFieldHelperDescribedBy(fieldId, error, helperText);

  useEffect(() => {
    inputRef.current?.select();
    // Mount-time select: the field opens with its value highlighted, so the
    // first keystroke replaces it.
  }, []);

  const stepBy = (delta: bigint) => {
    setDraft(undefined);
    void helpers.setValue((field.value ?? 0n) + delta);
  };

  const content = (
    <Stack>
      <InputGroup>
        <Button
          type="button"
          variant="control"
          onClick={() => stepBy(-step)}
          isDisabled={isDisabled}
          aria-label={decrementAriaLabel ?? 'Decrease'}
        >
          <MinusIcon />
        </Button>
        <TextInput
          id={fieldId}
          name={name}
          type="text"
          inputMode="numeric"
          ref={inputRef}
          value={draftValue}
          placeholder={placeholder}
          onKeyDown={(event) => {
            if (INVALID_SIGNED_INTEGER_KEYS.has(event.key)) {
              event.preventDefault();
            }
          }}
          onChange={(event, value) => {
            if (!SIGNED_INTEGER_PATTERN.test(value)) {
              event.currentTarget.value = draftValue;
              return;
            }
            setDraft(value);
            void helpers.setValue(parseSignedBigInt(value));
          }}
          onFocus={() => {
            inputRef.current?.select();
          }}
          onClick={(event) => {
            // Clicking puts the caret somewhere inside the text; keep the
            // whole value selected so a keystroke still replaces it.
            event.currentTarget.select();
          }}
          onBlur={(event) => {
            field.onBlur(event);
            setDraft(undefined);
          }}
          isDisabled={isDisabled}
          validated={validated}
          aria-label={label}
          aria-invalid={error ? true : undefined}
          aria-describedby={helperDescribedBy}
        />
        <Button
          type="button"
          variant="control"
          onClick={() => stepBy(step)}
          isDisabled={isDisabled}
          aria-label={incrementAriaLabel ?? 'Increase'}
        >
          <PlusIcon />
        </Button>
      </InputGroup>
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

export default StepperBigIntField;
