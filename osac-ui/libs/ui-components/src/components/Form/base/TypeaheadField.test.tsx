import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import TypeaheadField from './TypeaheadField';

const options = [
  { value: 'compute.vcpus', label: 'vCPUs (cores)' },
  { value: 'compute.memory_gib', label: 'Memory (GiB)' },
];

const renderField = () =>
  render(
    <TestProviders>
      <Formik initialValues={{ dimension: '' }} onSubmit={() => undefined}>
        {({ values }) => (
          <>
            <TypeaheadField
              name="dimension"
              label="Dimension"
              fieldId="quota-dimension"
              options={options}
              isCreatable
            />
            <output data-testid="dimension">{values.dimension}</output>
          </>
        )}
      </Formik>
    </TestProviders>,
  );

describe('TypeaheadField', () => {
  it('selects a known dimension from the typeahead', async () => {
    const user = userEvent.setup();
    renderField();

    await user.click(screen.getByRole('button', { name: 'Dimension' }));
    await user.click(screen.getByRole('option', { name: 'vCPUs (cores)' }));

    expect(screen.getByTestId('dimension')).toHaveTextContent('compute.vcpus');
  });

  it('accepts a free-form dimension id', async () => {
    const user = userEvent.setup();
    renderField();

    const toggle = screen.getByRole('button', { name: 'Dimension' });
    await user.click(toggle);
    await user.type(screen.getByRole('combobox'), 'compute.gpu.a100');
    await user.click(screen.getByRole('option', { name: 'Use "compute.gpu.a100"' }));

    expect(screen.getByTestId('dimension')).toHaveTextContent('compute.gpu.a100');
  });

  it('trims spaces from the free-form input before it reaches the form value', async () => {
    const user = userEvent.setup();
    renderField();

    await user.click(screen.getByRole('button', { name: 'Dimension' }));
    await user.type(screen.getByRole('combobox'), '  custom.dimension.id  ');

    expect(screen.getByTestId('dimension')).toHaveTextContent('custom.dimension.id');
  });
});
