import type { Dispatch, SetStateAction } from 'react';
import { useCallback } from 'react';
import { useSearchParams } from 'react-router-dom';

import { SEARCH_PARAM } from '@osac/ui-components/hooks/use-page-filter';

/** Returns a callback that clears every list-page filter: the search and the
 * given filter URL parameters are removed from the address bar, and the reset
 * key is bumped so a pending debounced search never repopulates them. */
export const useClearAllFilters = (
  filterParams: readonly string[],
  setSearchResetKey: Dispatch<SetStateAction<number>>,
): VoidFunction => {
  const [, setSearchParams] = useSearchParams();

  return useCallback(() => {
    setSearchResetKey((key) => key + 1);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          for (const param of filterParams) {
            next.delete(param);
          }
          return next;
        },
        { replace: true },
      );
    });
  }, [filterParams, setSearchParams, setSearchResetKey]);
};
