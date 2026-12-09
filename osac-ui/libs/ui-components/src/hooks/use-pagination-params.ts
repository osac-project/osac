import { useCallback, useEffect } from 'react';
import { useSearchParams } from 'react-router-dom';

import { INT32_MAX } from '@osac/ui-components/validation/number';

const LIMIT_PARAM = 'limit';
export const PAGE_PARAM = 'page';

/** Aligns with fulfillment `GenericDAO` default `maxLimit` (see generic_dao.go). */
export const MAX_PAGE_SIZE = 1000;

export const DEFAULT_PAGE_SIZE = 20;

const isNumericParam = (value: string | null, minVal = 0): value is string => {
  const numeric = value ? Number.parseInt(value) : Number.NaN;
  return Number.isSafeInteger(numeric) && numeric >= minVal;
};

const valueFromParam = (value: string | null, defaultValue: number, minVal = 0) =>
  isNumericParam(value, minVal) ? Number.parseInt(value) : defaultValue;

export const usePaginationParams = (
  defaultLimit = DEFAULT_PAGE_SIZE,
): {
  page: number;
  limit: number;
  offset: number;
  setPage: (page: number) => void;
  setLimit: (limit: number, page?: number) => void;
} => {
  const [searchParams, setSearchParams] = useSearchParams();
  const limitParam = searchParams.get(LIMIT_PARAM);
  const pageParam = searchParams.get(PAGE_PARAM);

  const requestedLimit = valueFromParam(limitParam, defaultLimit, 1);
  const limit: number = Math.min(requestedLimit, MAX_PAGE_SIZE);
  const parsedPage = valueFromParam(pageParam, 1, 1);
  const maxPageForOffset = Math.floor(INT32_MAX / limit) + 1;
  const page: number = Math.min(parsedPage, maxPageForOffset);

  const setLimit = useCallback(
    (limitValue: number, pageValue?: number) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set(LIMIT_PARAM, String(limitValue));
          if (pageValue !== undefined) {
            next.set(PAGE_PARAM, String(pageValue));
          }
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams],
  );

  const setPage = useCallback(
    (pageValue: number) => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.set(PAGE_PARAM, String(pageValue));
          const limitFromUrl = prev.get(LIMIT_PARAM);
          if (!isNumericParam(limitFromUrl, 1)) {
            next.set(LIMIT_PARAM, String(defaultLimit));
          }
          return next;
        },
        { replace: true },
      );
    },
    [setSearchParams, defaultLimit],
  );

  return {
    page,
    limit,
    offset: (page - 1) * limit,
    setPage,
    setLimit,
  };
};

export const useValidatePageParam = (
  isLoading: boolean,
  totalItems: number,
  offset: number,
  limit: number,
  setPage: (page: number) => void,
  hasError = false,
) => {
  useEffect(() => {
    if (isLoading || hasError) {
      return;
    }

    if (totalItems === 0) {
      if (offset > 0) {
        setPage(1);
      }
      return;
    }

    if (offset >= totalItems) {
      setPage(Math.max(Math.ceil(totalItems / limit), 1));
    }
  }, [hasError, isLoading, offset, totalItems, limit, setPage]);
};
