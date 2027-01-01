import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik, useFormikContext } from 'formik';
import { describe, expect, it } from 'vitest';

import CheckboxGroupField from './CheckboxGroupField';

const OPTIONS = [
  { value: 'info', label: 'Info' },
  { value: 'warning', label: 'Warning' },
  { value: 'critical', label: 'Critical' },
];

const FormikArrayObserver = ({ name }: { name: string }) => {
  const { values } = useFormikContext<Record<string, string[]>>();
  return <span aria-label="Formik values">{JSON.stringify(values[name])}</span>;
};

describe('CheckboxGroupField', () => {
  it('checks and unchecks options, preserving the stored order', async () => {
    const user = userEvent.setup();

    render(
      <Formik initialValues={{ severities: ['warning'] }} onSubmit={() => undefined}>
        <>
          <CheckboxGroupField
            name="severities"
            label="Severity"
            fieldId="subscription-severities"
            options={OPTIONS}
          />
          <FormikArrayObserver name="severities" />
        </>
      </Formik>,
    );

    expect(screen.getByRole('checkbox', { name: 'Warning' })).toBeChecked();
    expect(screen.getByLabelText('Formik values').textContent).toBe('["warning"]');

    await user.click(screen.getByRole('checkbox', { name: 'Critical' }));
    expect(screen.getByLabelText('Formik values').textContent).toBe('["warning","critical"]');

    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    expect(screen.getByLabelText('Formik values').textContent).toBe('["critical"]');
  });

  it('applies the sort when provided', async () => {
    const user = userEvent.setup();

    render(
      <Formik initialValues={{ severities: [] }} onSubmit={() => undefined}>
        <>
          <CheckboxGroupField
            name="severities"
            label="Severity"
            fieldId="subscription-severities"
            options={[
              { value: 3, label: 'Three' },
              { value: 1, label: 'One' },
              { value: 2, label: 'Two' },
            ]}
            sort={(left, right) => left - right}
          />
          <FormikArrayObserver name="severities" />
        </>
      </Formik>,
    );

    await user.click(screen.getByRole('checkbox', { name: 'Two' }));
    await user.click(screen.getByRole('checkbox', { name: 'One' }));
    await user.click(screen.getByRole('checkbox', { name: 'Three' }));
    expect(screen.getByLabelText('Formik values').textContent).toBe('[1,2,3]');
  });
});
