import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  SearchInput,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { Secret, Secrets } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SecretCard from './SecretCard.tsx';
import SecretDeleteModal from './SecretDeleteModal.tsx';
import SecretTable from './SecretTable.tsx';
import TypeFilter from './TypeFilter.tsx';
import {
  TYPE_FILTER_TO_ENUM,
  TYPE_PARAM,
  type TypeFilterValue,
  isTypeFilterValue,
} from './utils.ts';
import ListPage from '../Page/ListPage';
import ListPagePaginatedBody from '../Page/ListPagePaginatedBody';
import ProjectFilter from '../Page/ProjectFilter';
import CreateButton from '../Primitives/CreateButton.tsx';
import ViewSwitcher from '../Primitives/ViewSwitcher.tsx';

const SECRETS_VIEW_KEY = 'secrets';

const SECRETS_LIST_CLEAR_FILTER_PARAMS = [PROJECT_FILTER_PARAM, TYPE_PARAM];

const SecretListPage = () => {
  const navigate = useNavigate();
  const { t } = useTranslation();
  const [deleteTarget, setDeleteTarget] = useState<Secret>();
  const { projects, setProjects, role } = useSession();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [type, setType, clearTypeFilter] = useArrayPageFilter<TypeFilterValue>(
    TYPE_PARAM,
    isTypeFilterValue,
  );
  const projectFilter = useProjectFilterQuery<Secret>();
  const [viewType] = useViewType(SECRETS_VIEW_KEY);

  const typeFilter = type.map((t) => TYPE_FILTER_TO_ENUM[t]);

  // show only shared and system secrets for cloud provider admin
  const projectAndTenantFilter =
    role === 'admin'
      ? cel<Secret>((filter) => filter.field('metadata.tenant').isIn(['shared', 'system']))
      : projectFilter;

  const filter = useMemo(
    () =>
      cel<Secret>((filter) =>
        filter.and(
          projectAndTenantFilter,
          search ? filter.field('metadata.name').contains(search) : undefined,
          type.length
            ? filter.or(...typeFilter.map((f) => filter.field('type').equals(f)))
            : undefined,
        ),
      ),
    [projectAndTenantFilter, search, type.length, typeFilter],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Secrets, { filter, limit: limit, offset });

  const items = data?.items ?? [];
  const isLoading = dataLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const handleEdit = (secret: Secret) => navigate(`/secrets/${secret.id}/edit`);
  const handleDelete = (secret: Secret) => setDeleteTarget(secret);

  const isFiltered = Boolean(search || (role !== 'admin' && projects.length) || typeFilter.length);

  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearAllFilters(
    SECRETS_LIST_CLEAR_FILTER_PARAMS,
    undefined,
    setProjects,
  );

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No secrets found')} headingLevel="h2">
      <EmptyStateBody>{t('No secrets are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No secrets match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, type, or search term.')}{' '}
        <Button variant="link" isInline onClick={clearAllFilters}>
          {t('Clear all filters')}
        </Button>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <>
      {deleteTarget && (
        <SecretDeleteModal
          secret={deleteTarget}
          onClose={() => setDeleteTarget(undefined)}
          onSuccess={() => setDeleteTarget(undefined)}
        />
      )}
      <ListPage
        title={t('Secrets')}
        description={t(
          'Store credentials for use at launch. Encrypted at rest in the platform vault.',
        )}
        actions={
          <CreateButton service={Secrets} to="/secrets/create">
            {t('Create secret')}
          </CreateButton>
        }
        error={error}
      >
        <Stack>
          <StackItem>
            <ListPageToolbar
              isFiltered={isFiltered}
              onClearAllFilters={showEmptyState ? undefined : clearAllFilters}
            >
              <Toolbar>
                <ToolbarContent>
                  <ToolbarGroup>
                    {role !== 'admin' && (
                      <ToolbarItem>
                        <ProjectFilter />
                      </ToolbarItem>
                    )}
                    <TypeFilter type={type} onClear={clearTypeFilter} onToggle={setType} />
                    <ToolbarItem>
                      <SearchInput
                        placeholder={t('Search secrets')}
                        value={search}
                        onChange={(_e, v) => setSearch(v)}
                        onClear={() => setSearch('')}
                        aria-label={t('Search secrets')}
                      />
                    </ToolbarItem>
                  </ToolbarGroup>
                  <ToolbarGroup align={{ default: 'alignEnd' }}>
                    <ToolbarItem>
                      <ViewSwitcher pageKey={SECRETS_VIEW_KEY} />
                    </ToolbarItem>
                  </ToolbarGroup>
                </ToolbarContent>
              </Toolbar>
            </ListPageToolbar>
          </StackItem>
          <StackItem>
            <ListPagePaginatedBody
              hidePagination={dataLoading || showEmptyState}
              itemCount={total}
              limit={limit}
              page={page}
              setPage={setPage}
              setLimit={setLimit}
              isLoading={isLoading}
              error={error}
            >
              {showEmptyState ? (
                emptyState
              ) : viewType === 'cards' ? (
                <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                  {items.map((secret) => (
                    <GalleryItem key={secret.id}>
                      <SecretCard
                        secret={secret}
                        onEdit={() => handleEdit(secret)}
                        onDelete={() => handleDelete(secret)}
                      />
                    </GalleryItem>
                  ))}
                </Gallery>
              ) : (
                <SecretTable items={items} onEdit={handleEdit} onDelete={handleDelete} />
              )}
            </ListPagePaginatedBody>
          </StackItem>
        </Stack>
      </ListPage>
    </>
  );
};

export default SecretListPage;
