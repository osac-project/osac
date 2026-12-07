import { describe, expect, it, vi } from 'vitest';

import { fetchAllListPages } from './list-pagination';

describe('fetchAllListPages', () => {
  it('collects pages until the reported total is satisfied', async () => {
    const fetchPage = vi.fn((offset: number) =>
      Promise.resolve(
        offset === 0 ? { items: ['a'], size: 1, total: 2 } : { items: ['b'], size: 1, total: 2 },
      ),
    );

    await expect(fetchAllListPages(fetchPage)).resolves.toEqual({
      items: ['a', 'b'],
      size: 2,
      total: 2,
    });
    expect(fetchPage.mock.calls.map(([offset]) => offset)).toEqual([0, 1]);
  });

  it('rejects an empty page before the reported total is reached', async () => {
    const fetchPage = vi.fn((offset: number) =>
      Promise.resolve(
        offset === 0 ? { items: ['a'], size: 1, total: 2 } : { items: [], size: 0, total: 2 },
      ),
    );

    await expect(fetchAllListPages(fetchPage)).rejects.toThrow(
      'The list ended before all results were loaded.',
    );
  });

  it('returns an empty first page when the total is zero', async () => {
    const fetchPage = vi.fn(() => Promise.resolve({ items: [] as string[], size: 0, total: 0 }));

    await expect(fetchAllListPages(fetchPage)).resolves.toEqual({
      items: [],
      size: 0,
      total: 0,
    });
    expect(fetchPage).toHaveBeenCalledOnce();
  });
});
