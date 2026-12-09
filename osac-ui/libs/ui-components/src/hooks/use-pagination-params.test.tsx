import { MemoryRouter, useLocation } from 'react-router-dom';
import { act, renderHook } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { MAX_PAGE_SIZE, usePaginationParams } from './use-pagination-params';

const makeWrapper = (initialEntries: string[] = ['/']) => {
  const Wrapper = ({ children }: { children: React.ReactNode }) => (
    <MemoryRouter initialEntries={initialEntries}>{children}</MemoryRouter>
  );
  Wrapper.displayName = 'Wrapper';
  return Wrapper;
};

describe('usePaginationParams', () => {
  it('defaults to page 1 with 10 items per page', () => {
    const { result } = renderHook(() => usePaginationParams(), {
      wrapper: makeWrapper(['/']),
    });

    expect(result.current.page).toBe(1);
    expect(result.current.limit).toBe(20);
    expect(result.current.offset).toBe(0);
  });

  it('reads page and limit from the URL', () => {
    const { result } = renderHook(() => usePaginationParams(), {
      wrapper: makeWrapper(['/?page=3&limit=25']),
    });

    expect(result.current.page).toBe(3);
    expect(result.current.limit).toBe(25);
    expect(result.current.offset).toBe(50);
  });

  it('caps limit and offset using the supported list limit', () => {
    const { result } = renderHook(() => usePaginationParams(20), {
      wrapper: makeWrapper(['/?page=3&limit=2000']),
    });

    expect(result.current.limit).toBe(MAX_PAGE_SIZE);
    expect(result.current.offset).toBe(2 * MAX_PAGE_SIZE);
  });

  it('falls back to defaults for invalid URL values', () => {
    const { result } = renderHook(() => usePaginationParams(), {
      wrapper: makeWrapper(['/?page=abc&limit=none']),
    });

    expect(result.current.page).toBe(1);
    expect(result.current.limit).toBe(20);
    expect(result.current.offset).toBe(0);
  });

  it('writes page and limit into the URL', () => {
    const { result } = renderHook(
      () => {
        const location = useLocation();
        const pagination = usePaginationParams();
        return { ...pagination, search: location.search };
      },
      { wrapper: makeWrapper(['/']) },
    );

    act(() => {
      result.current.setPage(2);
    });
    act(() => {
      result.current.setLimit(20);
    });

    const params = new URLSearchParams(result.current.search);
    expect(params.get('page')).toBe('2');
    expect(params.get('limit')).toBe('20');
  });

  it('preserves page from the URL without resetting on remount', () => {
    const { result, rerender } = renderHook(() => usePaginationParams(), {
      wrapper: makeWrapper(['/?page=3']),
    });

    expect(result.current.page).toBe(3);
    rerender();
    expect(result.current.page).toBe(3);
  });
});
