import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import CardRadioField from './CardRadioField';

const options: { value: 'link' | 'later'; title: string; description: string }[] = [
  { value: 'link', title: 'Link now', description: 'Choose an account.' },
  { value: 'later', title: 'Set up later', description: 'Link an account another time.' },
];

const renderCardRadioField = ({
  initialValue = 'link',
  selectedValue,
  initialErrors,
  initialTouched,
  validate,
}: {
  initialValue?: 'link' | 'later' | '';
  selectedValue?: 'link' | 'later';
  initialErrors?: { choice?: string };
  initialTouched?: { choice?: boolean };
  validate?: (values: { choice: string }) => { choice?: string };
} = {}) => {
  render(
    <Formik
      initialValues={{ choice: initialValue }}
      initialErrors={initialErrors}
      initialTouched={initialTouched}
      validate={validate}
      onSubmit={() => undefined}
    >
      {({ values }) => (
        <>
          <CardRadioField
            name="choice"
            label="Billing choice"
            selectedLabel="Selected"
            fieldId="billing-choice"
            options={options}
            selectedValue={selectedValue}
          />
          <output aria-label="formik-value">{values.choice || '(empty)'}</output>
        </>
      )}
    </Formik>,
  );
};

describe('CardRadioField', () => {
  it('updates Formik when an option is selected with the keyboard', async () => {
    const user = userEvent.setup();
    renderCardRadioField();

    await user.click(screen.getByRole('radio', { name: 'Link now' }));
    await user.keyboard('{ArrowRight}');

    expect(screen.getByRole('radio', { name: 'Set up later' })).toBeChecked();
    expect(screen.getByLabelText('formik-value')).toHaveTextContent('later');
  });

  it('uses selectedValue for display without changing the Formik value', () => {
    renderCardRadioField({ selectedValue: 'later' });

    expect(screen.getByRole('radio', { name: 'Set up later' })).toBeChecked();
    expect(screen.getByRole('radio', { name: 'Link now' })).not.toBeChecked();
    expect(screen.getByLabelText('formik-value')).toHaveTextContent('link');
  });

  it('shows a touched required-field error', () => {
    renderCardRadioField({
      initialValue: '',
      initialErrors: { choice: 'Choose a billing option' },
      initialTouched: { choice: true },
    });

    expect(screen.getByRole('radiogroup', { name: /Billing choice/ })).toBeInTheDocument();
    expect(screen.getByText('Choose a billing option')).toBeInTheDocument();
  });

  it('shows the field error only after the field is blurred', async () => {
    const user = userEvent.setup();
    renderCardRadioField({
      initialValue: '',
      initialErrors: { choice: 'Choose a billing option' },
      validate: () => ({ choice: 'Choose a billing option' }),
    });

    expect(screen.queryByText('Choose a billing option')).not.toBeInTheDocument();

    screen.getByRole('radio', { name: 'Link now' }).focus();
    await user.tab();

    expect(screen.getByText('Choose a billing option')).toBeInTheDocument();
  });
});
