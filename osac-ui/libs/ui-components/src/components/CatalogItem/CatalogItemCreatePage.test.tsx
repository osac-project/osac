import { Route, Routes } from 'react-router-dom';
import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { CatalogItemCreatePage } from './CatalogItemCreatePage';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.mock('../../hooks/use-session', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../hooks/use-session')>();
  return {
    ...actual,
    useSession: () => ({ role: 'tenant-admin' }),
  };
});

const renderCreatePage = (routerEntries: string[]) =>
  renderWithProviders(
    <Routes>
      <Route path="/catalog/:kind/create" element={<CatalogItemCreatePage />} />
    </Routes>,
    { routerEntries },
  );

describe('CatalogItemCreatePage', () => {
  it('renders the bare metal catalog item wizard for the bm kind', () => {
    renderCreatePage(['/catalog/bm/create']);

    expect(
      screen.getByRole('heading', { name: 'Create bare metal catalog item' }),
    ).toBeInTheDocument();
  });

  it('renders the cluster catalog item wizard for the cluster kind', () => {
    renderCreatePage(['/catalog/cluster/create']);

    expect(
      screen.getByRole('heading', { name: 'Create cluster catalog item' }),
    ).toBeInTheDocument();
  });

  it('renders the compute catalog item wizard for the vm kind', () => {
    renderCreatePage(['/catalog/vm/create']);

    expect(
      screen.getByRole('heading', { name: 'Create virtual machine catalog item' }),
    ).toBeInTheDocument();
  });

  it('shows a not-found page for an unrecognized catalog item kind', () => {
    renderCreatePage(['/catalog/not-a-kind/create']);

    expect(screen.getByRole('heading', { name: 'Catalog item not found' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Return to catalog' })).toBeInTheDocument();
  });
});
