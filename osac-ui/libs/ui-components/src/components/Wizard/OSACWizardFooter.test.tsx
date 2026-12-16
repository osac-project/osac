import { Code, ConnectError } from '@connectrpc/connect';
import { Wizard, WizardStep } from '@patternfly/react-core';
import { screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import type { FormikErrors } from 'formik';
import { describe, expect, it, vi } from 'vitest';

import { OSACWizardFooter } from './OSACWizardFooter';
import { renderWithProviders } from '../../test-utils/TestProviders';
import TextField from '../Form/base/TextField';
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

const validationStepHasErrors = (stepId: string, errors: FormikErrors<FormValues>) =>
  stepId === 'general' && Boolean(errors.name);

const renderValidationWizard = (onSubmit: () => Promise<void> = () => Promise.resolve()) =>
  renderWithProviders(
    <Formik<FormValues>
      initialValues={{ name: '' }}
      validate={(values) => (values.name ? {} : { name: 'Name is required' })}
      onSubmit={onSubmit}
    >
      <FieldValidationProvider>
        <Wizard
          navAriaLabel="Wizard steps"
          startIndex={2}
          footer={
            <OSACWizardFooter
              onCancel={vi.fn()}
              stepHasErrors={validationStepHasErrors}
              error={undefined}
            />
          }
        >
          <WizardStep id="general" name="General">
            <TextField name="name" label="Name" fieldId="name" isRequired />
          </WizardStep>
          <WizardStep id="review" name="Review">
            <div>Review content</div>
          </WizardStep>
        </Wizard>
      </FieldValidationProvider>
    </Formik>,
    { routerEntries: ['/'] },
  );

describe('OSACWizardFooter invalid step redirect', () => {
  it('shows the invalid step, marks it as failed and moves focus to the first invalid field', async () => {
    const onSubmit = vi.fn(() => Promise.resolve());
    const { user } = renderValidationWizard(onSubmit);

    await user.click(screen.getByRole('button', { name: 'Create' }));

    const nameField = await screen.findByRole('textbox', { name: 'Name' });
    const generalNavItem = screen.getByRole('button', { name: /General/ });
    expect(generalNavItem).toHaveAttribute('aria-current', 'step');
    expect(generalNavItem).toHaveClass('pf-m-danger');
    expect(generalNavItem).toHaveTextContent(', error');
    await waitFor(() => expect(document.activeElement).toBe(nameField));
    expect(nameField).toHaveAttribute('aria-invalid', 'true');
    expect(onSubmit).not.toHaveBeenCalled();
  });

  it('clears the failed status once the step validates', async () => {
    const { user } = renderValidationWizard();

    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(await screen.findByRole('button', { name: /General/ })).toHaveClass('pf-m-danger');
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'tenant-1');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Review content')).toBeInTheDocument();
    const generalNavItem = screen.getByRole('button', { name: 'General' });
    expect(generalNavItem).not.toHaveClass('pf-m-danger');
    expect(generalNavItem).not.toHaveTextContent(', error');
  });

  it('clears the failed status when the wizard submits successfully', async () => {
    const onSubmit = vi.fn(() => Promise.resolve());
    const { user } = renderValidationWizard(onSubmit);

    await user.click(screen.getByRole('button', { name: 'Create' }));
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'tenant-1');
    await user.click(screen.getByRole('button', { name: 'Review' }));
    expect(screen.getByRole('button', { name: /General/ })).toHaveClass('pf-m-danger');

    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce());
    expect(screen.getByRole('button', { name: 'General' })).not.toHaveClass('pf-m-danger');
  });
});
