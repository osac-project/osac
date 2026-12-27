import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Form, Formik } from 'formik';
import { describe, expect, it, vi } from 'vitest';

import { INT64_MAX } from '@osac/ui-components/validation/number';

import BigIntStepperField from './BigIntStepperField';

const renderField = (
  props: {
    initial?: bigint;
    min?: bigint;
    max?: bigint;
    isDisabled?: boolean;
    onSubmit?: (value: bigint | undefined) => void;
  } = {},
) => {
  const { min, max, initial, isDisabled, onSubmit } = props;
  const submit = vi.fn((value: bigint | undefined) => value);
  render(
    <Formik<{ value: bigint | undefined }>
      initialValues={{ value: initial }}
      onSubmit={(values) => {
        (onSubmit ?? submit)(values.value);
      }}
    >
      <Form>
        <BigIntStepperField
          name="value"
          label="New limit (cores)"
          fieldId="new-limit"
          isDisabled={isDisabled}
          min={min}
          max={max}
        />
        <button type="submit">Submit</button>
      </Form>
    </Formik>,
  );
  return submit;
};

describe('BigIntStepperField', () => {
  it('steps the value up and down by one', async () => {
    const user = userEvent.setup();
    renderField();

    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.click(screen.getByRole('button', { name: 'Increase value' }));
    expect(input).toHaveValue('1');
    await user.click(screen.getByRole('button', { name: 'Increase value' }));
    expect(input).toHaveValue('2');
    await user.click(screen.getByRole('button', { name: 'Decrease value' }));
    expect(input).toHaveValue('1');
  });

  it('clamps at the minimum and disables the minus button', async () => {
    const user = userEvent.setup();
    renderField({ initial: 0n });

    expect(screen.getByRole('button', { name: 'Decrease value' })).toBeDisabled();
    expect(screen.getByRole('textbox', { name: 'New limit (cores)' })).toHaveValue('0');
    await user.click(screen.getByRole('button', { name: 'Increase value' }));
    expect(screen.getByRole('textbox', { name: 'New limit (cores)' })).toHaveValue('1');
  });

  it('clamps at the maximum without bigint precision loss', async () => {
    const user = userEvent.setup();
    renderField({ initial: INT64_MAX });

    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    expect(input).toHaveValue('9223372036854775807');
    expect(screen.getByRole('button', { name: 'Increase value' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Decrease value' }));
    expect(input).toHaveValue('9223372036854775806');
  });

  it('preserves bigint precision beyond 2^53 when typing and submitting', async () => {
    const onSubmit = vi.fn();
    const user = userEvent.setup();
    renderField({ onSubmit });

    await user.type(screen.getByRole('textbox', { name: 'New limit (cores)' }), '9007199254740993');
    await user.click(screen.getByRole('button', { name: 'Submit' }));

    expect(onSubmit).toHaveBeenCalledWith(9007199254740993n);
  });

  it('ignores non-numeric keystrokes', async () => {
    const user = userEvent.setup();
    renderField();

    const input = screen.getByRole('textbox', { name: 'New limit (cores)' });
    await user.type(input, 'ab-');
    expect(input).toHaveValue('');
    await user.type(input, '-5');
    expect(input).toHaveValue('5');
  });

  it('disables the input and both buttons when isDisabled', () => {
    renderField({ initial: 5n, isDisabled: true });

    expect(screen.getByRole('textbox', { name: 'New limit (cores)' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Decrease value' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Increase value' })).toBeDisabled();
  });
});
