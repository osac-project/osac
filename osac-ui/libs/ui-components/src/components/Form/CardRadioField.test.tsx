import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik } from 'formik';
import { describe, expect, it, vi } from 'vitest';

import CardRadioField, { type CardRadioFieldOption } from './CardRadioField';

const options: CardRadioFieldOption<'link' | 'later'>[] = [
  { value: 'link', title: 'Link now', description: 'Choose an account.' },
  { value: 'later', title: 'Set up later', description: 'Link an account another time.' },
];

const renderCardRadioField = ({
  initialValue = 'link',
  selectedValue,
  isDisabled = false,
  initialErrors,
  initialTouched,
  onSelect,
}: {
  initialValue?: 'link' | 'later' | '';
  selectedValue?: 'link' | 'later';
  isDisabled?: boolean;
  initialErrors?: { choice?: string };
  initialTouched?: { choice?: boolean };
  onSelect?: (value: 'link' | 'later') => void;
} = {}) => {
  render(
    <Formik
      initialValues={{ choice: initialValue }}
      initialErrors={initialErrors}
      initialTouched={initialTouched}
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
            isRequired
            isDisabled={isDisabled}
            onSelect={onSelect}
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
    const onSelect = vi.fn();
    renderCardRadioField({ onSelect });

    await user.click(screen.getByRole('radio', { name: 'Link now' }));
    await user.keyboard('{ArrowRight}');

    expect(screen.getByRole('radio', { name: 'Set up later' })).toBeChecked();
    expect(screen.getByLabelText('formik-value')).toHaveTextContent('later');
    expect(onSelect).toHaveBeenCalledWith('later');
  });

  it('uses selectedValue for display without changing the Formik value', () => {
    renderCardRadioField({ selectedValue: 'later' });

    expect(screen.getByRole('radio', { name: 'Set up later' })).toBeChecked();
    expect(screen.getByRole('radio', { name: 'Link now' })).not.toBeChecked();
    expect(screen.getByLabelText('formik-value')).toHaveTextContent('link');
  });

  it('disables every option and prevents selection', async () => {
    const user = userEvent.setup();
    renderCardRadioField({ isDisabled: true });

    const laterOption = screen.getByRole('radio', { name: 'Set up later' });
    expect(laterOption).toBeDisabled();

    await user.click(laterOption);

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
});
