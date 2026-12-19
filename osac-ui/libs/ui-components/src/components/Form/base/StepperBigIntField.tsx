import BigIntField from './BigIntField';

interface StepperBigIntFieldProps {
  name: string;
  label: string;
  fieldId: string;
  isRequired?: boolean;
  isDisabled?: boolean;
  helperText?: string;
  placeholder?: string;
  decrementAriaLabel: string;
  incrementAriaLabel: string;
  asFormGroup?: boolean;
  labelInfo?: React.ReactNode;
  minValue?: bigint;
}

/**
 * A signed whole-number field with - and + steppers on each side of a free
 * text input. The text is selected on focus, so typing replaces the current
 * value. Negatives are allowed unless the caller supplies `minValue`; bounds
 * belong in the Formik validation schema of the caller.
 */
const StepperBigIntField = ({
  decrementAriaLabel,
  incrementAriaLabel,
  minValue,
  ...props
}: StepperBigIntFieldProps) => (
  <BigIntField
    {...props}
    stepper={{
      decrementAriaLabel,
      incrementAriaLabel,
      minValue,
    }}
  />
);

export default StepperBigIntField;
