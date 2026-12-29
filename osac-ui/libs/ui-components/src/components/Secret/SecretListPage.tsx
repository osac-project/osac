import { useMemo, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import {
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { Secrets as PublicSecrets, Secret } from '@osac/types';
import {
  type Project as PrivateProject,
  Projects as PrivateProjects,
  Secrets as PrivateSecrets,
  Tenants as PrivateTenants,
} from '@osac/types/private';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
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
  TYPE_FILTER_TO_ENUM,
  TYPE_PARAM,
  TypeFilterValue,
  isTypeFilterValue,
  privateSecretToPublicSecret,
} from './utils.ts';
import ListPage from '../Page/ListPage';
import ListPageBody from '../Page/ListPageBody';
import ProjectFilter from '../Page/ProjectFilter';
import CreateButton from '../Primitives/CreateButton.tsx';
import MultiSelectFilter from '../Primitives/MultiSelectFilter';
import ViewSwitcher from '../Primitives/ViewSwitcher.tsx';

const SECRETS_VIEW_KEY = 'secrets';
const TENANT_FILTER_PARAM = 'tenant';
const TENANT_PROJECT_FILTER_PARAM = 'tenantProject';
const ROOT_TENANT_PROJECT_FILTER_VALUE = '__secret_root_project__';

const SecretListPage = () => {
  const navigate = useNavigate();
  const { t } = useTranslation();
  const [searchParams, setSearchParams] = useSearchParams();
  const [deleteTarget, setDeleteTarget] = useState<Secret>();
  const { projects, setProjects, role } = useSession();
  const selectedTenant = searchParams.get(TENANT_FILTER_PARAM) ?? '';
  const tenantProjectParam = searchParams.get(TENANT_PROJECT_FILTER_PARAM);
  const selectedTenantProject =
    !selectedTenant || tenantProjectParam === null
      ? ''
      : tenantProjectParam === ''
        ? ROOT_TENANT_PROJECT_FILTER_VALUE
        : tenantProjectParam;
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [typeFilter, toggleTypeFilter, clearTypeFilter] = useArrayPageFilter<TypeFilterValue>(
    TYPE_PARAM,
    isTypeFilterValue,
  );
  const projectFilter = useProjectFilterQuery<Secret>();
  const [viewType] = useViewType(SECRETS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const {
    data: tenantsData,
    isLoading: tenantsLoading,
    error: tenantsError,
  } = useListAllResources(PrivateTenants, undefined, { enabled: role === 'admin' });
  const privateProjectFilter = selectedTenant
    ? cel<PrivateProject>((filter) => filter.field('metadata.tenant').equals(selectedTenant))
    : undefined;
  const {
    data: projectData,
    isLoading: projectsLoading,
    error: projectsError,
  } = useListAllResources(PrivateProjects, privateProjectFilter, {
    enabled: role === 'admin' && Boolean(selectedTenant),
  });
  const tenantOptions = useMemo(
    () =>
      (tenantsData?.items ?? [])
        .map((tenant) => ({
          value: tenant.id,
          label: tenant.metadata?.name || tenant.id,
        }))
        .sort((left, right) => left.label.localeCompare(right.label)),
    [tenantsData],
  );
  const projectOptions = useMemo(() => {
    const tenantProjects = (projectData?.items ?? [])
      .filter(
        (project) => project.metadata?.tenant === selectedTenant && Boolean(project.metadata?.name),
      )
      .map((project) => ({
        value: project.metadata?.name ?? project.id,
        label: project.metadata?.name ?? project.id,
      }))
      .sort((left, right) => left.label.localeCompare(right.label));

    return [{ value: ROOT_TENANT_PROJECT_FILTER_VALUE, label: t('Root') }, ...tenantProjects];
  }, [projectData, selectedTenant, t]);

  const toggleTenantFilter = (tenant: string) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if ((next.get(TENANT_FILTER_PARAM) ?? '') === tenant) {
          next.delete(TENANT_FILTER_PARAM);
        } else {
          next.set(TENANT_FILTER_PARAM, tenant);
        }
        next.delete(TENANT_PROJECT_FILTER_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const clearTenantFilter = () => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete(TENANT_FILTER_PARAM);
        next.delete(TENANT_PROJECT_FILTER_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const toggleTenantProjectFilter = (project: string) => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        const currentProject = next.get(TENANT_PROJECT_FILTER_PARAM);
        const selectedProject =
          currentProject === null
            ? ''
            : currentProject === ''
              ? ROOT_TENANT_PROJECT_FILTER_VALUE
              : currentProject;

        if (selectedProject === project) {
          next.delete(TENANT_PROJECT_FILTER_PARAM);
        } else {
          next.set(
            TENANT_PROJECT_FILTER_PARAM,
            project === ROOT_TENANT_PROJECT_FILTER_VALUE ? '' : project,
          );
        }
        return next;
      },
      { replace: true },
    );
  };

  const clearTenantProjectFilter = () => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete(TENANT_PROJECT_FILTER_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const projectAndTenantFilter =
    role === 'admin'
      ? selectedTenant
        ? cel<Secret>((filter) => {
            const projectName =
              selectedTenantProject === ROOT_TENANT_PROJECT_FILTER_VALUE
                ? ''
                : selectedTenantProject;
            return filter.and(
              filter.field('metadata.tenant').equals(selectedTenant),
              selectedTenantProject
                ? filter.field('metadata.project').equals(projectName)
                : undefined,
            );
          })
        : cel<Secret>((filter) => filter.field('metadata.tenant').isIn(['shared', 'system']))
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

  const publicListQuery = useListResource(PublicSecrets, { filter }, { enabled: role !== 'admin' });
  const privateListQuery = useListResource(
    PrivateSecrets,
    { filter },
    { enabled: role === 'admin' },
  );

  const items =
    role === 'admin'
      ? (privateListQuery.data?.items ?? []).map(privateSecretToPublicSecret)
      : (publicListQuery.data?.items ?? []);
  const isLoading =
    role === 'admin'
      ? privateListQuery.isLoading || privateListQuery.isPlaceholderData
      : publicListQuery.isLoading || publicListQuery.isPlaceholderData;
  const error = role === 'admin' ? privateListQuery.error : publicListQuery.error;

  const handleEdit = (secret: Secret) => navigate(`/secrets/${secret.id}/edit`);
  const handleDelete = (secret: Secret) => setDeleteTarget(secret);

  const isFiltered = Boolean(
    search ||
    selectedTenant ||
    (role === 'admin' && selectedTenantProject) ||
    (role !== 'admin' && projects.length) ||
    typeFilter.length,
  );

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
          next.delete(TENANT_FILTER_PARAM);
          next.delete(TENANT_PROJECT_FILTER_PARAM);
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
          role === 'admin' ? (
            <CreateButton service={PrivateSecrets} to="/secrets/create">
              {t('Create secret')}
            </CreateButton>
          ) : (
            <CreateButton service={PublicSecrets} to="/secrets/create">
              {t('Create secret')}
            </CreateButton>
          )
        }
        error={error}
      >
        <Stack hasGutter>
          <StackItem>
            <ListPageToolbar clearAllFilters={clearAllFilters}>
              <ToolbarContent>
                <ToolbarGroup>
                  {role === 'admin' && (
                    <MultiSelectFilter
                      label={t('Tenant')}
                      options={tenantOptions}
                      selected={selectedTenant ? [selectedTenant] : []}
                      onToggle={toggleTenantFilter}
                      onClear={clearTenantFilter}
                      isLoading={tenantsLoading}
                      error={tenantsError}
                      errorTitle={t('Unable to load tenants')}
                    />
                  )}
                  {role === 'admin' ? (
                    <MultiSelectFilter
                      label={t('Project')}
                      options={projectOptions}
                      selected={selectedTenantProject ? [selectedTenantProject] : []}
                      onToggle={toggleTenantProjectFilter}
                      onClear={clearTenantProjectFilter}
                      isLoading={projectsLoading}
                      error={projectsError}
                      errorTitle={t('Failed to fetch projects')}
                      isDisabled={!selectedTenant}
                    />
                  ) : (
                    <ProjectFilter />
                  )}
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
            </ListPageToolbar>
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
