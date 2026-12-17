import { useMemo } from 'react';
import {
  Pagination,
  PaginationTitles,
  PaginationVariant,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { useValidatePageParam } from '@osac/ui-components/hooks/use-pagination-params';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ListPageBody from './ListPageBody';

type ListPagePaginatedBodyProps = {
  itemsTitle?: string;
  itemCount: number;
  limit: number;
  page: number;
  setPage: (page: number) => void;
  setLimit: (limit: number, page?: number) => void;
  isLoading: boolean;
  error?: unknown;
  hidePagination?: boolean;
};

const ListPagePaginatedBody = ({
  itemsTitle, // optional, add only if the item type should be shown in the pagination controls
  itemCount,
  limit,
  page,
  setPage,
  setLimit,
  isLoading,
  error,
  children,
  hidePagination = false,
}: React.PropsWithChildren<ListPagePaginatedBodyProps>) => {
  const { t } = useTranslation();
  const offset = (page - 1) * limit;
  useValidatePageParam(isLoading, itemCount, offset, limit, setPage, Boolean(error));

  const paginationTitles: PaginationTitles = useMemo(
    () => ({
      items: itemsTitle,
      itemsPerPage: t('Items per page'),
      perPageSuffix: t('per page'),
      toFirstPageAriaLabel: t('Go to first page'),
      toPreviousPageAriaLabel: t('Go to previous page'),
      toLastPageAriaLabel: t('Go to last page'),
      toNextPageAriaLabel: t('Go to next page'),
      currPageAriaLabel: t('Current page'),
      paginationAriaLabel: t('Pagination'),
      ofWord: t('of'),
    }),
    [t, itemsTitle],
  );

  return (
    <Stack hasGutter>
      {!hidePagination && (
        <Pagination
          className="pf-v6-u-display-none pf-v6-u-display-flex-on-md"
          itemCount={itemCount}
          perPage={limit}
          page={page}
          onSetPage={(_event, nextPage) => setPage(nextPage)}
          onPerPageSelect={(_event, value, newPage) => setLimit(value, newPage)}
          isSticky
          titles={paginationTitles}
        />
      )}
      <StackItem className="pf-v6-u-display-none-on-md" />
      {/* used for spacing when top paging is hidden at low res */}
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error}>
          {children}
        </ListPageBody>
      </StackItem>
      {!hidePagination && (
        <Pagination
          className="pf-v6-u-display-none-on-md"
          itemCount={itemCount}
          perPage={limit}
          page={page}
          onSetPage={(_event, nextPage) => setPage(nextPage)}
          onPerPageSelect={(_event, value, newPage) => setLimit(value, newPage)}
          isSticky
          variant={PaginationVariant.bottom}
          titles={paginationTitles}
        />
      )}
    </Stack>
  );
};

export default ListPagePaginatedBody;
