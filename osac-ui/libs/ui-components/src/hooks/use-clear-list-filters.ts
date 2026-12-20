import { useSearchParams } from 'react-router-dom';

import { SEARCH_PARAM } from './use-page-filter';

interface ClearListFiltersOptions {
  /** Extra URL parameters to clear; the search parameter always clears. */
  params?: readonly string[];
  /** Resets page-local filter state, such as the search input's reset key. */
  onClear?: () => void;
}

/**
 * Clears the URL-backed filters shared by the tenant list pages. Pages with a
 * project filter clear the session's project selection themselves, because not
 * every list has one.
 */
export const useClearListFilters = ({ params = [], onClear }: ClearListFiltersOptions = {}) => {
  const [, setSearchParams] = useSearchParams();

  return () => {
    onClear?.();
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          for (const param of params) {
            next.delete(param);
          }
          return next;
        },
        { replace: true },
      );
    });
  };
};
