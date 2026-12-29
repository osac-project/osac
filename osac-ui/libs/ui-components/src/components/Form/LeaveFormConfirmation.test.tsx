import { Link, useLocation } from 'react-router-dom';
import { act, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import LeaveFormConfirmation from './LeaveFormConfirmation';
import { renderWithProviders } from '../../test-utils/TestProviders';

interface Values {
  name: string;
}

/** Renders the current pathname so blocked and completed exits are observable. */
const LocationProbe = () => {
  const location = useLocation();
  return <code data-testid="location">{location.pathname}</code>;
};

const renderForm = (onSubmit: (values: Values) => Promise<void>) =>
  renderWithProviders(
    <>
      <LocationProbe />
      <Link to="/away">Leave the page</Link>
      <Formik<Values> initialValues={{ name: '' }} onSubmit={onSubmit}>
        {(form) => (
          <>
            <LeaveFormConfirmation />
            <button type="button" onClick={() => void form.setFieldValue('name', 'typed')}>
              Make dirty
            </button>
            <button type="button" onClick={() => void form.submitForm()}>
              Save
            </button>
          </>
        )}
      </Formik>
    </>,
    { routerEntries: ['/form'] },
  );

describe('LeaveFormConfirmation', () => {
  it('holds a route exit while a submit is in flight and resumes it when the save settles', async () => {
    const user = userEvent.setup();
    let resolveSave: () => void = () => undefined;
    renderForm(
      () =>
        new Promise<void>((resolve) => {
          resolveSave = resolve;
        }),
    );

    await user.click(screen.getByRole('button', { name: 'Make dirty' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.click(screen.getByRole('link', { name: 'Leave the page' }));

    // Mid-submit the exit never happens: the only way out is waiting, with
    // no discard escape hatch.
    expect(await screen.findByText('Saving in progress')).toBeInTheDocument();
    expect(screen.queryByText('Discard unsaved changes?')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Discard and close' })).not.toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent('/form');

    // The held exit resumes on its own once the save settles: nothing is in
    // flight anymore, so there is nothing to confirm either.
    act(() => {
      resolveSave();
    });
    await waitFor(() => expect(screen.getByTestId('location')).toHaveTextContent('/away'));
    expect(screen.queryByText('Saving in progress')).not.toBeInTheDocument();
    expect(screen.queryByText('Discard unsaved changes?')).not.toBeInTheDocument();
  });

  it('lets the user cancel a held exit and keep editing', async () => {
    const user = userEvent.setup();
    let resolveSave: () => void = () => undefined;
    renderForm(
      () =>
        new Promise<void>((resolve) => {
          resolveSave = resolve;
        }),
    );

    await user.click(screen.getByRole('button', { name: 'Make dirty' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await user.click(screen.getByRole('link', { name: 'Leave the page' }));

    expect(await screen.findByText('Saving in progress')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Keep editing' }));

    // The hold is cancelled: settling the save must not navigate away.
    expect(await screen.findByTestId('location')).toHaveTextContent('/form');
    expect(screen.queryByText('Saving in progress')).not.toBeInTheDocument();
    act(() => {
      resolveSave();
    });
    expect(screen.getByTestId('location')).toHaveTextContent('/form');
  });

  it('asks before discarding unsaved changes and lets the user discard and leave', async () => {
    const user = userEvent.setup();
    renderForm(() => Promise.resolve());

    await user.click(screen.getByRole('button', { name: 'Make dirty' }));
    await user.click(screen.getByRole('link', { name: 'Leave the page' }));

    expect(await screen.findByText('Discard unsaved changes?')).toBeInTheDocument();
    expect(screen.getByTestId('location')).toHaveTextContent('/form');

    await user.click(screen.getByRole('button', { name: 'Discard and close' }));

    expect(await screen.findByTestId('location')).toHaveTextContent('/away');
  });

  it('keeps the user on the page when they choose to keep editing', async () => {
    const user = userEvent.setup();
    renderForm(() => Promise.resolve());

    await user.click(screen.getByRole('button', { name: 'Make dirty' }));
    await user.click(screen.getByRole('link', { name: 'Leave the page' }));

    expect(await screen.findByText('Discard unsaved changes?')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Keep editing' }));

    expect(await screen.findByTestId('location')).toHaveTextContent('/form');
    expect(screen.queryByText('Discard unsaved changes?')).not.toBeInTheDocument();
  });

  it('lets a clean form leave without a prompt', async () => {
    const user = userEvent.setup();
    renderForm(() => Promise.resolve());

    await user.click(screen.getByRole('link', { name: 'Leave the page' }));

    expect(await screen.findByTestId('location')).toHaveTextContent('/away');
    expect(screen.queryByText('Discard unsaved changes?')).not.toBeInTheDocument();
    expect(screen.queryByText('Saving in progress')).not.toBeInTheDocument();
  });
});
