import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { AddOnOperatorSchema } from '@osac/types/private';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import AddOnOperatorDetailsPage from './AddOnOperatorDetailsPage';

const renderDetails = (
  operator = create(AddOnOperatorSchema, {
    id: 'alpha',
    title: 'Operator alpha',
    description: 'An operator for clusters',
    minOcpVersion: '4.17',
    maxOcpVersion: '4.19',
    dependencies: [{ id: 'dependency', name: 'Dependency' }],
    exclusions: [{ id: 'excluded', name: 'Excluded' }],
    published: false,
  }),
) =>
  renderWithProviders(
    <Routes>
      <Route
        path="/admin/infrastructure/add-on-operators/:operatorId"
        element={<AddOnOperatorDetailsPage />}
      />
    </Routes>,
    {
      routerEntries: ['/admin/infrastructure/add-on-operators/alpha'],
      apiFixtures: { privateAddOnOperators: [operator] },
    },
  );

describe('AddOnOperatorDetailsPage', () => {
  it('shows the operator contract and toggles publication from its button', async () => {
    const { user } = renderDetails();

    expect(await screen.findByRole('heading', { name: 'Operator alpha' })).toBeInTheDocument();
    expect(screen.getByText('An operator for clusters')).toBeInTheDocument();
    expect(screen.getByText('4.17')).toBeInTheDocument();
    expect(screen.getByText('4.19')).toBeInTheDocument();
    expect(screen.getByText('Dependency')).toBeInTheDocument();
    expect(screen.getByText('Excluded')).toBeInTheDocument();
    expect(screen.getByText('Status')).toBeInTheDocument();
    expect(screen.getByText('Unpublished')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Publish Operator alpha' }));
    await waitFor(() => expect(screen.getByText('Live')).toBeInTheDocument());
    await user.click(screen.getByRole('button', { name: 'Unpublish Operator alpha' }));
    await waitFor(() => expect(screen.getByText('Unpublished')).toBeInTheDocument());
  });

  it('shows a usable not-found state', async () => {
    renderWithProviders(
      <Routes>
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={<AddOnOperatorDetailsPage />}
        />
      </Routes>,
      { routerEntries: ['/admin/infrastructure/add-on-operators/missing'] },
    );

    expect(
      await screen.findByRole('heading', { name: 'Add-on operator not found' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Return to add-on operators' })).toBeInTheDocument();
  });

  it('retries a failed detail request', async () => {
    const operator = create(AddOnOperatorSchema, { id: 'alpha', title: 'Operator alpha' });
    const get = vi.fn().mockImplementation(() => {
      if (get.mock.calls.length === 1) {
        throw new ConnectError('detail unavailable', Code.Unavailable);
      }
      return { object: operator };
    });
    const { user } = renderWithProviders(
      <Routes>
        <Route
          path="/admin/infrastructure/add-on-operators/:operatorId"
          element={<AddOnOperatorDetailsPage />}
        />
      </Routes>,
      {
        routerEntries: ['/admin/infrastructure/add-on-operators/alpha'],
        transportOverrides: { onPrivateAddOnOperatorGet: get },
      },
    );

    expect(
      await screen.findByRole('heading', { name: 'Could not load add-on operator' }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('heading', { name: 'Operator alpha' })).toBeInTheDocument();
    expect(get).toHaveBeenCalledTimes(2);
  });
});
