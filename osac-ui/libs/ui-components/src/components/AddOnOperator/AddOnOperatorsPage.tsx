import { useEffect } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Pagination,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { AddOnOperators as PrivateAddOnOperators } from '@osac/types/private';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import QueryErrorState from '@osac/ui-components/components/Resource/QueryErrorState';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { SEARCH_PARAM } from '@osac/ui-components/hooks/use-page-filter';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AddOnOperatorCard from './AddOnOperatorCard';
import AddOnOperatorsTable from './AddOnOperatorsTable';

const PAGE_SIZE = 10;
const PAGE_PARAM = 'page';
const VIEW_KEY = 'add-on-operators';

const AddOnOperatorsPage = () => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(PrivateAddOnOperators, 'list');
  const [searchParams, setSearchParams] = useSearchParams();
  const [viewType] = useViewType(VIEW_KEY);
  const search = searchParams.get(SEARCH_PARAM) ?? '';
  const pageValue = Number(searchParams.get(PAGE_PARAM));
  const page = Number.isInteger(pageValue) && pageValue > 0 ? pageValue : 1;
  const filter = search ? 'this.title.contains(' + JSON.stringify(search) + ')' : undefined;
  const { data, isLoading, isPlaceholderData, error, refetch } = useListResource(
    PrivateAddOnOperators,
    { filter, limit: PAGE_SIZE, offset: (page - 1) * PAGE_SIZE },
    { enabled: allowed },
  );
  const loading = isLoading || isPlaceholderData;
  const operators = data?.items ?? [];
  const total = data?.total ?? 0;

  useEffect(() => {
    if (!allowed || loading || error || !data || total === 0) {
      return;
    }

    const lastPage = Math.ceil(total / PAGE_SIZE);
    if (page > lastPage) {
      setSearchParams(
        (previous) => {
          const next = new URLSearchParams(previous);
          if (lastPage === 1) {
            next.delete(PAGE_PARAM);
          } else {
            next.set(PAGE_PARAM, String(lastPage));
          }
          return next;
        },
        { replace: true },
      );
    }
  }, [allowed, data, error, loading, page, setSearchParams, total]);

  const setSearch = (value: string) => {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous);
        if (value) {
          next.set(SEARCH_PARAM, value);
        } else {
          next.delete(SEARCH_PARAM);
        }
        next.delete(PAGE_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const setPage = (nextPage: number) => {
    setSearchParams((previous) => {
      const next = new URLSearchParams(previous);
      if (nextPage === 1) {
        next.delete(PAGE_PARAM);
      } else {
        next.set(PAGE_PARAM, String(nextPage));
      }
      return next;
    });
  };

  if (!allowed) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  const clearAllFilters = () => {
    setSearch('');
  };

  return (
    <ListPage
      title={t('Add-on operators')}
      description={t('Review and publish operators available for cluster catalogs.')}
      error={error}
    >
      <Stack hasGutter>
        <StackItem>
          <ListPageToolbar isFiltered={Boolean(search)} onClearAllFilters={clearAllFilters}>
            <Toolbar>
              <ToolbarContent>
                <ToolbarItem>
                  <DebounceSearchInput
                    value={search}
                    onChange={setSearch}
                    placeholder={t('Search add-on operators')}
                    aria-label={t('Search add-on operators')}
                  />
                </ToolbarItem>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={VIEW_KEY} />
                  </ToolbarItem>
                </ToolbarGroup>
              </ToolbarContent>
            </Toolbar>
          </ListPageToolbar>
        </StackItem>
        <StackItem>
          {error ? (
            <QueryErrorState
              error={error}
              mode="page"
              title={t('Could not load add-on operators')}
              secondaryAction={{ label: t('Retry'), onClick: () => void refetch() }}
            />
          ) : (
            <ListPageBody isLoading={loading}>
              {operators.length === 0 ? (
                <EmptyState
                  titleText={
                    search
                      ? t('No add-on operators match your search')
                      : t('No add-on operators found')
                  }
                  headingLevel="h2"
                >
                  <EmptyStateBody>
                    {search ? (
                      <>
                        {t('Try a different search term.')}{' '}
                        <Button variant="link" isInline onClick={clearAllFilters}>
                          {t('Clear all filters')}
                        </Button>
                      </>
                    ) : (
                      t('No add-on operators are available yet.')
                    )}
                  </EmptyStateBody>
                </EmptyState>
              ) : viewType === 'cards' ? (
                <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                  {operators.map((operator) => (
                    <GalleryItem key={operator.id}>
                      <AddOnOperatorCard operator={operator} />
                    </GalleryItem>
                  ))}
                </Gallery>
              ) : (
                <AddOnOperatorsTable operators={operators} />
              )}
            </ListPageBody>
          )}
        </StackItem>
        {!loading && !error && total > PAGE_SIZE && (
          <StackItem>
            <Pagination
              itemCount={total}
              perPage={PAGE_SIZE}
              page={page}
              onSetPage={(_event, nextPage) => setPage(nextPage)}
            />
          </StackItem>
        )}
      </Stack>
    </ListPage>
  );
};

export default AddOnOperatorsPage;
