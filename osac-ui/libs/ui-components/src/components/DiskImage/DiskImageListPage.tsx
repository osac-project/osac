import { useMemo, useState } from 'react';
import {
  Checkbox,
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
  ToolbarToggleGroup,
} from '@patternfly/react-core';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';

import { Architecture, DiskImageLifecycle, DiskImages, GuestOSFamily } from '@osac/types';
import { Tenants } from '@osac/types/private';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import SingleSelectFilter from '@osac/ui-components/components/Primitives/SingleSelectFilter';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import DiskImageCard from './DiskImageCard';
import DiskImageTable from './DiskImageTable';
import { diskImageFieldIds } from './fieldIds';
import { useListResource } from '../../api/use-resource';
import { diskImageListRequestFilter } from '../../api/v1/disk-image';
import { SEARCH_PARAM, useArrayPageFilter, usePageFilter } from '../../hooks/use-page-filter';
import ListPage from '../Page/ListPage';
import ListPagePaginatedBody from '../Page/ListPagePaginatedBody';

type GuestOsFamilyFilterValue = 'linux' | 'windows';
const GUEST_OS_FAMILY_PARAM = 'guestOsFamily';
const isGuestOsFamilyFilterValue = (value: string): value is GuestOsFamilyFilterValue =>
  value === 'linux' || value === 'windows';
const GUEST_OS_FAMILY_FILTER_TO_ENUM: Record<GuestOsFamilyFilterValue, GuestOSFamily> = {
  linux: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
  windows: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
};

type ArchitectureFilterValue = 'amd64' | 'arm64' | 's390x';
const ARCHITECTURE_PARAM = 'architecture';
const isArchitectureFilterValue = (value: string): value is ArchitectureFilterValue =>
  value === 'amd64' || value === 'arm64' || value === 's390x';
const ARCHITECTURE_FILTER_TO_ENUM: Record<ArchitectureFilterValue, Architecture> = {
  amd64: Architecture.AMD64,
  arm64: Architecture.ARM64,
  s390x: Architecture.S390X,
};

type LifecycleFilterValue = 'available' | 'deprecated';
const LIFECYCLE_PARAM = 'lifecycle';
const isLifecycleFilterValue = (value: string): value is LifecycleFilterValue =>
  value === 'available' || value === 'deprecated';
const LIFECYCLE_FILTER_TO_ENUM: Record<LifecycleFilterValue, DiskImageLifecycle> = {
  available: DiskImageLifecycle.AVAILABLE,
  deprecated: DiskImageLifecycle.DEPRECATED,
};

type ScopeFilterValue = 'global' | 'tenant';
const SCOPE_PARAM = 'scope';
const isScopeFilterValue = (value: string): value is ScopeFilterValue =>
  value === 'global' || value === 'tenant';

const SHOW_OBSOLETE_PARAM = 'showObsolete';
const DISK_IMAGES_VIEW_KEY = 'disk-images-view';

const FILTER_PARAMS = [GUEST_OS_FAMILY_PARAM, ARCHITECTURE_PARAM, LIFECYCLE_PARAM, SCOPE_PARAM];

const DiskImageListPage = () => {
  const { t } = useTranslation();

  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [guestOsFamilyParam, setGuestOsFamilyParam] = usePageFilter(GUEST_OS_FAMILY_PARAM);
  const [architectureFilter, toggleArchitectureFilter, clearArchitectureFilter] =
    useArrayPageFilter(ARCHITECTURE_PARAM, isArchitectureFilterValue);
  const [lifecycleFilter, toggleLifecycleFilter, clearLifecycleFilter] = useArrayPageFilter(
    LIFECYCLE_PARAM,
    isLifecycleFilterValue,
  );
  const [scopeParam, setScopeParam] = usePageFilter(SCOPE_PARAM);
  const [showObsoleteParam, setShowObsoleteParam] = usePageFilter(SHOW_OBSOLETE_PARAM);

  const guestOsFamily = isGuestOsFamilyFilterValue(guestOsFamilyParam)
    ? GUEST_OS_FAMILY_FILTER_TO_ENUM[guestOsFamilyParam]
    : undefined;
  const architecture = architectureFilter.map((value) => ARCHITECTURE_FILTER_TO_ENUM[value]);
  const lifecycle = lifecycleFilter.map((value) => LIFECYCLE_FILTER_TO_ENUM[value]);
  const scope = isScopeFilterValue(scopeParam) ? scopeParam : undefined;
  const showObsolete = showObsoleteParam === 'true';
  const [viewType] = useViewType(DISK_IMAGES_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const filter = useMemo(
    () =>
      diskImageListRequestFilter({
        search,
        guestOsFamily,
        architecture,
        lifecycle,
        showObsolete,
        scope,
      }),
    [architecture, guestOsFamily, lifecycle, scope, search, showObsolete],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: diskImageLoading,
    isPlaceholderData,
    error: error,
  } = useListResource(DiskImages, { filter, limit: limit, offset });

  const diskImages = data?.items ?? [];
  const isLoading = diskImageLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const { data: tenantsResponse } = useListResource(Tenants);
  const tenants = tenantsResponse?.items ?? [];
  const guestOsFamilyOptions: FilterOption<GuestOsFamilyFilterValue>[] = [
    { value: 'linux', label: t('Linux') },
    { value: 'windows', label: t('Windows') },
  ];
  const architectureOptions: FilterOption<ArchitectureFilterValue>[] = [
    { value: 'amd64', label: 'amd64' },
    { value: 'arm64', label: 'arm64' },
    { value: 's390x', label: 's390x' },
  ];
  const lifecycleOptions: FilterOption<LifecycleFilterValue>[] = [
    { value: 'available', label: t('Available') },
    { value: 'deprecated', label: t('Deprecated') },
  ];
  const scopeOptions: FilterOption<ScopeFilterValue>[] = [
    { value: 'global', label: t('Global') },
    { value: 'tenant', label: t('Tenant') },
  ];

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const isFiltered = Boolean(
    search ||
    guestOsFamilyParam ||
    architectureFilter.length ||
    lifecycleFilter.length ||
    scopeParam,
  );
  const showEmptyState = !isLoading && !error && diskImages.length === 0;

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No disk images found')} headingLevel="h2">
      <EmptyStateBody>{t('No disk images are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No disk images match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different guest OS family, architecture, lifecycle, scope, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Disk images')}
      description={t('Manage disk images available for provisioning virtual machines.')}
      error={error}
      actions={
        <CreateButton service={DiskImages} to="/admin/infrastructure/disk-images/create">
          {t('Create disk image')}
        </CreateButton>
      }
    >
      <Stack>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarToggleGroup toggleIcon={<RhUiFilterFillIcon />} breakpoint="xl">
                <ToolbarGroup variant="filter-group">
                  <SingleSelectFilter
                    label={t('Guest OS family')}
                    options={guestOsFamilyOptions}
                    selected={
                      isGuestOsFamilyFilterValue(guestOsFamilyParam)
                        ? guestOsFamilyParam
                        : undefined
                    }
                    onSelect={(value) => setGuestOsFamilyParam(value)}
                    onClear={() => setGuestOsFamilyParam('')}
                  />
                  <MultiSelectFilter
                    label={t('Architecture')}
                    options={architectureOptions}
                    selected={architectureFilter}
                    onToggle={toggleArchitectureFilter}
                    onClear={clearArchitectureFilter}
                  />
                  <MultiSelectFilter
                    label={t('Lifecycle')}
                    options={lifecycleOptions}
                    selected={lifecycleFilter}
                    onToggle={toggleLifecycleFilter}
                    onClear={clearLifecycleFilter}
                  />
                  <SingleSelectFilter
                    label={t('Scope')}
                    options={scopeOptions}
                    selected={scope}
                    onSelect={(value) => setScopeParam(value)}
                    onClear={() => setScopeParam('')}
                  />
                </ToolbarGroup>
              </ToolbarToggleGroup>
              <ToolbarGroup>
                <ToolbarFilter
                  categoryName={t('Search')}
                  labels={search ? [search] : undefined}
                  deleteLabel={() => setSearch('')}
                >
                  <DebounceSearchInput
                    placeholder={t('Search disk images by name…')}
                    value={search}
                    onChange={(value) => setSearch(value)}
                    aria-label={t('Search disk images')}
                    resetKey={searchResetKey}
                  />
                </ToolbarFilter>
                <ToolbarItem>
                  <Checkbox
                    id={diskImageFieldIds.showObsolete}
                    label={t('Show obsolete')}
                    isChecked={showObsolete}
                    onChange={(_event, checked) => setShowObsoleteParam(checked ? 'true' : '')}
                  />
                </ToolbarItem>
              </ToolbarGroup>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={DISK_IMAGES_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </ListPageToolbar>
        </StackItem>
        <StackItem>
          <ListPagePaginatedBody
            hidePagination={diskImageLoading || showEmptyState}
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
                {diskImages.map((diskImage) => (
                  <GalleryItem key={diskImage.id}>
                    <DiskImageCard diskImage={diskImage} tenants={tenants} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <DiskImageTable diskImages={diskImages} tenants={tenants} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default DiskImageListPage;
