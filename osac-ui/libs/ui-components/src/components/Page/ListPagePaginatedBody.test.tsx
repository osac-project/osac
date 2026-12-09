import { useLocation } from 'react-router-dom';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';

import ListPagePaginatedBody from './ListPagePaginatedBody';
import { renderWithProviders } from '../../test-utils/TestProviders';

const PaginatedListHarness = ({ itemCount }: { itemCount: number }) => {
  const location = useLocation();
  const { page, limit, setPage, setLimit } = usePaginationParams();

  return (
    <>
      <span data-testid="location-search">{location.search}</span>
      <ListPagePaginatedBody
        itemCount={itemCount}
        limit={limit}
        page={page}
        setPage={setPage}
        setLimit={setLimit}
        isLoading={false}
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>
    </>
  );
};

describe('ListPagePaginatedBody', () => {
  it('renders list content with pagination when data is ready', () => {
    renderWithProviders(
      <ListPagePaginatedBody
        itemCount={25}
        limit={10}
        page={1}
        setPage={vi.fn()}
        setLimit={vi.fn()}
        isLoading={false}
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>,
    );

    expect(screen.getByText('Disk image list')).toBeInTheDocument();
    expect(screen.getAllByRole('navigation', { name: 'Pagination' })).toHaveLength(2);
  });

  it('corrects the page when the current page is past the last page', () => {
    const setPage = vi.fn();
    renderWithProviders(
      <ListPagePaginatedBody
        itemCount={5}
        limit={10}
        page={2}
        setPage={setPage}
        setLimit={vi.fn()}
        isLoading={false}
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>,
    );

    expect(setPage).toHaveBeenCalledWith(1);
  });

  it('does not correct the page while a list request has failed', () => {
    const setPage = vi.fn();
    renderWithProviders(
      <ListPagePaginatedBody
        itemCount={0}
        limit={10}
        page={3}
        setPage={setPage}
        setLimit={vi.fn()}
        isLoading={false}
        error={new Error('request failed')}
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>,
    );

    expect(setPage).not.toHaveBeenCalled();
  });

  it('does not correct the page when the list is empty on page 1', () => {
    const setPage = vi.fn();
    renderWithProviders(
      <ListPagePaginatedBody
        itemCount={0}
        limit={10}
        page={1}
        setPage={setPage}
        setLimit={vi.fn()}
        isLoading={false}
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>,
    );

    expect(setPage).not.toHaveBeenCalled();
  });

  it('updates page and limit together when increasing page size from a later page', async () => {
    const { user } = renderWithProviders(<PaginatedListHarness itemCount={25} />, {
      routerEntries: ['/?page=3&limit=10'],
    });

    const [optionsToggle] = screen.getAllByRole('button', { name: '21 - 25 of 25' });
    await user.click(optionsToggle);
    await user.click(screen.getByText('50 per page'));

    await waitFor(() => {
      const params = new URLSearchParams(screen.getByTestId('location-search').textContent ?? '');
      expect(params.get('page')).toBe('1');
      expect(params.get('limit')).toBe('50');
    });
  });

  it('shows a loading spinner instead of children while loading', () => {
    renderWithProviders(
      <ListPagePaginatedBody
        itemCount={0}
        limit={10}
        page={1}
        setPage={vi.fn()}
        setLimit={vi.fn()}
        isLoading
      >
        <p>Disk image list</p>
      </ListPagePaginatedBody>,
    );

    expect(screen.queryByText('Disk image list')).not.toBeInTheDocument();
    expect(screen.getByRole('progressbar')).toBeInTheDocument();
  });
});
