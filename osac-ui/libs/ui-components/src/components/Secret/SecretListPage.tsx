import { useMemo, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import {
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { Secret, Secrets } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import TypeFilter from '@osac/ui-components/components/Secret/TypeFilter';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SecretCard from './SecretCard.tsx';
import SecretDeleteModal from './SecretDeleteModal.tsx';
import SecretTable from './SecretTable.tsx';
import {
  SecretTypeFilterValue,
  TYPE_FILTER_TO_ENUM,
  TYPE_PARAM,
  isTypeFilterValue,
} from './utils.ts';
import ListPage from '../Page/ListPage';
import ListPageBody from '../Page/ListPageBody';
import ProjectFilter from '../Page/ProjectFilter';
import CreateButton from '../Primitives/CreateButton.tsx';
import ViewSwitcher from '../Primitives/ViewSwitcher.tsx';

const SECRETS_VIEW_KEY = 'secrets';

const SecretListPage = () => {
  const navigate = useNavigate();
  const { t } = useTranslation();
  const [, setSearchParams] = useSearchParams();
  const [deleteTarget, setDeleteTarget] = useState<Secret>();
  const { projects, setProjects, role } = useSession();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [typeFilter, toggleTypeFilter, clearTypeFilter] = useArrayPageFilter<SecretTypeFilterValue>(
    TYPE_PARAM,
    isTypeFilterValue,
  );
  const projectFilter = useProjectFilterQuery<Secret>();
  const [viewType] = useViewType(SECRETS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);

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
          typeFilter.length
            ? filter.field('type').isIn(typeFilter.map((t) => TYPE_FILTER_TO_ENUM[t]))
            : undefined,
        ),
      ),
    [projectAndTenantFilter, search, typeFilter],
  );

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Secrets, { filter });

  const items = data?.items ?? [];
  const isLoading = dataLoading || isPlaceholderData;

  const handleEdit = (secret: Secret) => navigate(`/secrets/${secret.id}/edit`);
  const handleDelete = (secret: Secret) => setDeleteTarget(secret);

  const isFiltered = Boolean(search || (role !== 'admin' && projects.length) || typeFilter.length);

  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = () => {
    setSearchResetKey((key) => key + 1);
    setProjects([]);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(PROJECT_FILTER_PARAM);
          next.delete(TYPE_PARAM);
          return next;
        },
        { replace: true },
      );
    });
  };

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No secrets found')} headingLevel="h2">
      <EmptyStateBody>{t('No secrets are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No secrets match your filters')} headingLevel="h2">
      <EmptyStateBody>{t('Try a different project, type, or search term.')}</EmptyStateBody>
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
        <Stack hasGutter>
          <StackItem>
            <Toolbar
              clearAllFilters={clearAllFilters}
              clearFiltersButtonText={t('Clear all filters')}
            >
              <ToolbarContent>
                <ToolbarGroup>
                  {role !== 'admin' && <ProjectFilter />}
                  <TypeFilter
                    typeFilter={typeFilter}
                    onToggle={toggleTypeFilter}
                    onClear={clearTypeFilter}
                  />
                  <ToolbarFilter
                    categoryName={t('Search')}
                    labels={search ? [search] : undefined}
                    deleteLabel={() => setSearch('')}
                  >
                    <DebounceSearchInput
                      placeholder={t('Search secrets')}
                      value={search}
                      onChange={setSearch}
                      aria-label={t('Search secrets')}
                      resetKey={searchResetKey}
                    />
                  </ToolbarFilter>
                </ToolbarGroup>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={SECRETS_VIEW_KEY} />
                  </ToolbarItem>
                </ToolbarGroup>
              </ToolbarContent>
            </Toolbar>
          </StackItem>
          <StackItem>
            <ListPageBody isLoading={isLoading} error={error}>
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
            </ListPageBody>
          </StackItem>
        </Stack>
      </ListPage>
    </>
  );
};

export default SecretListPage;
