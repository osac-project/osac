import { Dispatch, SetStateAction, useCallback } from 'react';
import { useSearchParams } from 'react-router-dom';

import { SEARCH_PARAM } from '@osac/ui-components/hooks/use-page-filter';
import { PAGE_PARAM } from '@osac/ui-components/hooks/use-pagination-params';

// Return a function to clear the page filter parameters. Clears the search and page search parameters and any params passed
export const useClearAllFilters = (
  filterParams: string[] = [],
  setSearchResetKey: Dispatch<SetStateAction<number>> | undefined,
  setProjects?: (projects: string[]) => void,
): (() => void) => {
  const [, setSearchParams] = useSearchParams();

  return useCallback(() => {
    const clearSearchParams = () => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          for (const param of filterParams) {
            next.delete(param);
          }
          next.delete(SEARCH_PARAM);
          next.delete(PAGE_PARAM);
          return next;
        },
        { replace: true },
      );
    };

    if (setSearchResetKey) {
      setSearchResetKey((key) => key + 1);
    }

    if (setProjects) {
      setProjects([]);
      requestAnimationFrame(() => clearSearchParams());
      return;
    }

    clearSearchParams();
  }, [setSearchParams, filterParams, setSearchResetKey, setProjects]);
};
