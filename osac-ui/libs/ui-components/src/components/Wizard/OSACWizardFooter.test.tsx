import { Code, ConnectError } from '@connectrpc/connect';
import { Wizard, WizardStep } from '@patternfly/react-core';
import { screen, waitFor, within } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it, vi } from 'vitest';

import { OSACWizardFooter } from './OSACWizardFooter';
import { renderWithProviders } from '../../test-utils/TestProviders';
import { FieldValidationProvider } from '../Form/FieldValidationContext';

const errorCases = [
  {
    label: 'InvalidArgument',
    code: Code.InvalidArgument,
    backendMessage: 'Volume size is invalid',
    expectedMessage: 'Volume size is invalid',
  },
  {
    label: 'AlreadyExists',
    code: Code.AlreadyExists,
    backendMessage: 'A volume with this name already exists',
    expectedMessage: 'A volume with this name already exists',
  },
  {
    label: 'PermissionDenied',
    code: Code.PermissionDenied,
    backendMessage: 'permission details from the backend',
    expectedMessage: 'permission details from the backend',
  },
  {
    label: 'Internal',
    code: Code.Internal,
    backendMessage: 'internal stack details',
    expectedMessage: 'internal stack details',
  },
] as const;

type FormValues = { name: string };

const renderFooter = (
  error: unknown,
  onSubmit: () => Promise<void> = () => Promise.resolve(),
  isEdit = false,
  errorDetails?: readonly string[],
) =>
  renderWithProviders(
    <Formik<FormValues> initialValues={{ name: '' }} onSubmit={onSubmit}>
      <FieldValidationProvider>
        <Wizard
          navAriaLabel="Wizard steps"
          footer={
            <OSACWizardFooter
              onCancel={vi.fn()}
              stepHasErrors={() => false}
              isEdit={isEdit}
              error={error}
              errorDetails={errorDetails}
            />
          }
        >
          <WizardStep id="review" name="Review">
            <div />
          </WizardStep>
        </Wizard>
      </FieldValidationProvider>
    </Formik>,
    { routerEntries: ['/'] },
  );

describe('OSACWizardFooter', () => {
  it.each(errorCases)(
    'maps $label to the create alert contract',
    ({ code, backendMessage, expectedMessage }) => {
      renderFooter(new ConnectError(backendMessage, code));

      const alert = screen
        .getByRole('heading', { name: 'Danger alert: Failed to create resource' })
        .closest('.pf-v6-c-alert');
      expect(alert).toHaveClass('pf-m-danger');
      expect(alert).toHaveTextContent('Failed to create resource');
      expect(alert).toHaveTextContent(expectedMessage);
    },
  );

  it.each([
    {
      label: 'PermissionDenied',
      code: Code.PermissionDenied,
      backendMessage: 'permission details from the backend',
      expectedMessage: 'permission details from the backend',
    },
    {
      label: 'Internal',
      code: Code.Internal,
      backendMessage: 'internal stack details',
      expectedMessage: 'internal stack details',
    },
  ])('maps $label to the edit alert contract', ({ code, backendMessage, expectedMessage }) => {
    renderFooter(new ConnectError(backendMessage, code), () => Promise.resolve(), true);

    const alert = screen
      .getByRole('heading', { name: 'Danger alert: Failed to edit resource' })
      .closest('.pf-v6-c-alert');
    expect(alert).toHaveClass('pf-m-danger');
    expect(alert).toHaveTextContent(expectedMessage);
  });

  it('disables the create button while Formik submission is pending', async () => {
    let resolveSubmit!: () => void;
    const onSubmit = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          resolveSubmit = resolve;
        }),
    );
    const { user } = renderFooter(undefined, onSubmit);
    const submitButton = screen.getByRole('button', { name: 'Create' });

    await user.click(submitButton);

    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(submitButton).toBeDisabled();

    resolveSubmit();
    await waitFor(() => expect(submitButton).toBeEnabled());
  });

  it('renders every structured error detail instead of the generic error message', () => {
    renderFooter(
      new ConnectError('INCOMPATIBLE_SECURE_BOOT_DECLARATIONS', Code.InvalidArgument),
      undefined,
      false,
      ['Instance type does not support Secure Boot', 'Disk image is not Secure Boot compatible'],
    );

    const alert = screen
      .getByRole('heading', { name: 'Danger alert: Failed to create resource' })
      .closest('.pf-v6-c-alert');
    expect(alert).not.toBeNull();
    expect(
      within(alert as HTMLElement).getByText('Instance type does not support Secure Boot'),
    ).toBeInTheDocument();
    expect(
      within(alert as HTMLElement).getByText('Disk image is not Secure Boot compatible'),
    ).toBeInTheDocument();
    expect(within(alert as HTMLElement).getAllByRole('listitem')).toHaveLength(2);
    expect(alert).not.toHaveTextContent('INCOMPATIBLE_SECURE_BOOT_DECLARATIONS');
  });
});

describe('OSACWizardFooter submission gate', () => {
  it('disables the submit button while the form has no changes', () => {
    renderWithProviders(
      <Formik<{ name: string }>
        initialValues={{ name: 'unchanged' }}
        onSubmit={() => Promise.resolve()}
      >
        <FieldValidationProvider>
          <Wizard
            navAriaLabel="Wizard steps"
            startIndex={2}
            footer={
              <OSACWizardFooter
                onCancel={vi.fn()}
                stepHasErrors={() => false}
                disableSubmitWhenPristine
                error={undefined}
              />
            }
          >
            <WizardStep id="general" name="General">
              <div />
            </WizardStep>
            <WizardStep id="review" name="Review">
              <div />
            </WizardStep>
          </Wizard>
        </FieldValidationProvider>
      </Formik>,
      { routerEntries: ['/'] },
    );

    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
  });
});
