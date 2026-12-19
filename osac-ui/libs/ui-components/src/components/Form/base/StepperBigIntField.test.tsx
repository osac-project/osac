import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Form, Formik } from 'formik';
import { describe, expect, it, vi } from 'vitest';
import * as Yup from 'yup';

import StepperBigIntField from './StepperBigIntField';

const renderField = (
  onSubmit = vi.fn(),
  initialValue: bigint | undefined = 0n,
  validationSchema?: Yup.AnyObjectSchema,
) => {
  render(
    <Formik
      initialValues={{ delta: initialValue }}
      validationSchema={validationSchema}
      onSubmit={onSubmit}
    >
      <Form>
        <StepperBigIntField
          name="delta"
          label="Adjustment (cores)"
          fieldId="adjustment"
          decrementAriaLabel="Decrease the adjustment"
          incrementAriaLabel="Increase the adjustment"
        />
        <button type="submit">Submit</button>
      </Form>
    </Formik>,
  );
  return onSubmit;
};

describe('StepperBigIntField', () => {
  it('selects the value on focus so typing replaces it', async () => {
    renderField(vi.fn(), 5n);
    const user = userEvent.setup();

    const input = screen.getByRole('textbox', { name: 'Adjustment (cores)' });
    await user.click(input);

    expect((input as HTMLInputElement).selectionStart).toBe(0);
    expect((input as HTMLInputElement).selectionEnd).toBe(1);

    await user.type(input, '12');
    expect(input).toHaveValue('12');
  });

  it('submits a negative adjustment as a signed bigint', async () => {
    const onSubmit = renderField(vi.fn(), 0n);
    const user = userEvent.setup();

    const input = screen.getByRole('textbox', { name: 'Adjustment (cores)' });
    await user.clear(input);
    await user.type(input, '-3');
    await user.click(screen.getByRole('button', { name: 'Submit' }));

    expect(onSubmit).toHaveBeenCalledWith({ delta: -3n }, expect.any(Object));
  });

  it('steps the value with the - and + buttons, including below zero', async () => {
    const onSubmit = renderField(vi.fn(), 0n);
    const user = userEvent.setup();

    await user.click(screen.getByRole('button', { name: 'Decrease the adjustment' }));
    await user.click(screen.getByRole('button', { name: 'Increase the adjustment' }));
    await user.click(screen.getByRole('button', { name: 'Increase the adjustment' }));
    await user.click(screen.getByRole('button', { name: 'Submit' }));

    expect(onSubmit).toHaveBeenCalledWith({ delta: 1n }, expect.any(Object));
  });

  it('rejects text that is not a signed whole number', async () => {
    const onSubmit = renderField(vi.fn(), 7n);
    const user = userEvent.setup();

    const input = screen.getByRole('textbox', { name: 'Adjustment (cores)' });
    await user.type(input, 'a');

    expect(input).toHaveValue('7');
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it('shows validation errors after a stepper button changes an untouched field', async () => {
    const validationSchema = Yup.object({
      delta: Yup.mixed<bigint>().test(
        'non-negative',
        'Enter zero or more.',
        (value) => value === undefined || value >= 0n,
      ),
    });
    renderField(vi.fn(), 0n, validationSchema);
    const user = userEvent.setup();

    await user.click(screen.getByRole('button', { name: 'Decrease the adjustment' }));

    expect(await screen.findByText('Enter zero or more.')).toBeInTheDocument();
  });
});
