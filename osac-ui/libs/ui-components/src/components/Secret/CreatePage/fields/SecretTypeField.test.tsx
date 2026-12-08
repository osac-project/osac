import { screen, within } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import SecretDataField from './SecretDataField';
import SecretTypeField from './SecretTypeField';
import { renderWithProviders } from '../../../../test-utils/TestProviders';
import { getSecretValues } from '../values';

const renderTypeField = (isEdit = false) =>
  renderWithProviders(
    <Formik initialValues={getSecretValues(null)} onSubmit={() => undefined}>
      <>
        <SecretTypeField isEdit={isEdit} />
        <SecretDataField />
      </>
    </Formik>,
  );

describe('SecretTypeField', () => {
  it('offers every supported type with a description in one dropdown', async () => {
    const { user } = renderTypeField();
    await user.click(screen.getByRole('button', { name: 'Secret type' }));

    const options = screen.getAllByRole('option');
    const labels = [
      'Opaque',
      'Kubeconfig',
      'Image pull secret',
      'SSH public key',
      'User data',
      'Single value',
      'Windows user data',
    ];
    expect(options).toHaveLength(labels.length);
    labels.forEach((label, index) => {
      expect(within(options[index]).getByText(label)).toBeInTheDocument();
    });
    expect(within(options[0]).getByText('Arbitrary key/value pairs')).toBeInTheDocument();
    expect(
      within(options[6]).getByText('Unattend.xml answer file for Windows'),
    ).toBeInTheDocument();

    await user.click(options[6]);
    expect(screen.getByRole('textbox', { name: 'Required key' })).toHaveValue('userdata');
    expect(screen.getByRole('textbox', { name: 'Windows user data' })).toBeInTheDocument();
  });

  it('preserves data on reselect and resets it when the type changes', async () => {
    const { user } = renderTypeField();
    await user.type(screen.getByRole('textbox', { name: 'Key' }), 'token');
    await user.type(screen.getByRole('textbox', { name: 'Value' }), 'keep-me');
    await user.click(screen.getByRole('button', { name: 'Secret type' }));
    await user.click(screen.getByRole('option', { name: /Opaque/ }));
    expect(screen.getByRole('textbox', { name: 'Key' })).toHaveValue('token');
    expect(screen.getByRole('textbox', { name: 'Value' })).toHaveValue('keep-me');

    await user.click(screen.getByRole('button', { name: 'Secret type' }));
    await user.click(screen.getByRole('option', { name: /Windows user data/ }));
    expect(screen.getByRole('textbox', { name: 'Required key' })).toHaveValue('userdata');
    expect(screen.getByRole('textbox', { name: 'Windows user data' })).toHaveValue('');
  });

  it('keeps type selection disabled while editing', () => {
    renderTypeField(true);
    expect(screen.getByRole('button', { name: 'Secret type' })).toBeDisabled();
  });
});
