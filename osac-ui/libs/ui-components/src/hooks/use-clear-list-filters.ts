import { useSearchParams } from 'react-router-dom';

import { SEARCH_PARAM } from './use-page-filter';
import { PROJECT_FILTER_PARAM, useSession } from './use-session';

interface ClearListFiltersOptions {
  /** Extra URL parameters to clear; search and the project filter always clear. */
  params?: readonly string[];
  /** Resets page-local filter state, such as the search input's reset key. */
  onClear?: () => void;
}

/**
 * Clears the URL-backed filters shared by the tenant list pages. The project
 * selection lives in the session, so it is cleared there as well.
 */
export const useClearListFilters = ({ params = [], onClear }: ClearListFiltersOptions = {}) => {
  const [, setSearchParams] = useSearchParams();
  const { setProjects } = useSession();

  return () => {
    onClear?.();
    setProjects([]);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(PROJECT_FILTER_PARAM);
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
