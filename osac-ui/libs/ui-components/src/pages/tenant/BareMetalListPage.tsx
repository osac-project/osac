import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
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
  ToolbarToggleGroup,
} from '@patternfly/react-core';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';

import {
  type BareMetalInstance,
  BareMetalInstanceTypes,
  BareMetalInstances,
  DiskImages,
} from '@osac/types';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { diskImageListRequestFilter } from '@osac/ui-components/api/v1/disk-image';
import { isBareMetalPowerStateFilter } from '@osac/ui-components/components/BareMetalInstance/bareMetalInstanceDisplay';
import { buildBareMetalListFilter } from '@osac/ui-components/components/BareMetalInstance/ListPage/baremetal-instance-list-filter';
import BareMetalInstanceCard from '@osac/ui-components/components/BareMetalInstance/ListPage/BareMetalInstanceCard';
import { BareMetalTable } from '@osac/ui-components/components/BareMetalInstance/ListPage/BareMetalTable';
import BareMetalInstanceTypeFilter from '@osac/ui-components/components/BareMetalInstance/ListPage/Filters/BareMetalInstanceTypeFilter';
import BareMetalPowerStateFilter from '@osac/ui-components/components/BareMetalInstance/ListPage/Filters/BareMetalPowerStateFilter';
import DiskImageFilter from '@osac/ui-components/components/DiskImage/DiskImageFilter';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const POWER_STATE_FILTER_PARAM = 'powerState';
const INSTANCE_TYPE_FILTER_PARAM = 'instanceType';
export const DISK_IMAGE_FILTER_PARAM = 'diskImage';

const BARE_METAL_LIST_VIEW_KEY = 'bare-metal-list';

export const BareMetalListPage = () => {
  const { t } = useTranslation();
  const [, setSearchParams] = useSearchParams();
  const { projects, setProjects } = useSession();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [powerStateFilters, togglePowerStateFilter, clearPowerStateFilter] = useArrayPageFilter(
    POWER_STATE_FILTER_PARAM,
    isBareMetalPowerStateFilter,
  );
  const [instanceTypeFilters, toggleInstanceTypeFilter, clearInstanceTypeFilter] =
    useArrayPageFilter(INSTANCE_TYPE_FILTER_PARAM, isNonEmptyArrayPageFilterValue);
  const [diskImageFilters, toggleDiskImageFilter, clearDiskImageFilters] = useArrayPageFilter(
    DISK_IMAGE_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );
  const [viewType] = useViewType(BARE_METAL_LIST_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const projectFilter = useProjectFilterQuery<BareMetalInstance>();

  const {
    data: instanceTypes,
    isLoading: instanceTypesLoading,
    error: instanceTypesError,
  } = useListResource(BareMetalInstanceTypes);

  const {
    data: diskImageData,
    isLoading: diskImagesLoading,
    error: diskImagesError,
  } = useListResource(DiskImages, {
    filter: diskImageListRequestFilter({}),
  });
  const diskImages = useMemo(() => diskImageData?.items ?? [], [diskImageData?.items]);

  const listFilter = useMemo(
    (): CelFilter<BareMetalInstance> | undefined =>
      buildBareMetalListFilter(projectFilter, {
        search,
        powerStates: powerStateFilters,
        instanceTypes: instanceTypeFilters,
        diskImages: diskImageFilters,
      }),
    [diskImageFilters, instanceTypeFilters, powerStateFilters, search, projectFilter],
  );

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error: instancesError,
  } = useListResource(BareMetalInstances, { filter: listFilter });

  const instances = data?.items ?? [];
  const isLoading = dataLoading || isPlaceholderData;

  const isFiltered = Boolean(
    search ||
    projects.length ||
    powerStateFilters.length ||
    instanceTypeFilters.length ||
    diskImageFilters.length,
  );
  const showEmptyState = !isLoading && !instancesError && instances.length === 0;

  const clearAllFilters = () => {
    setSearchResetKey((key) => key + 1);
    setProjects([]);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(PROJECT_FILTER_PARAM);
          next.delete(POWER_STATE_FILTER_PARAM);
          next.delete(INSTANCE_TYPE_FILTER_PARAM);
          next.delete(DISK_IMAGE_FILTER_PARAM);
          return next;
        },
        { replace: true },
      );
    });
  };

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No bare metal instances found')} headingLevel="h2">
      <EmptyStateBody>{t('No bare metal instances are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No bare metal instances match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, power state, instance type, disk image, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Bare Metal')}
      description={t('Monitor and manage bare metal instances across all projects.')}
      error={instancesError}
      actions={
        <CreateButton service={BareMetalInstances} to="/bare-metal/create">
          {t('Provision bare metal')}
        </CreateButton>
      }
    >
      <Stack hasGutter>
        <StackItem>
          <Toolbar
            collapseListedFiltersBreakpoint="md"
            clearAllFilters={clearAllFilters}
            clearFiltersButtonText={t('Clear all filters')}
            numberOfFiltersText={(count) => t('{{count}} applied filter', { count })}
          >
            <ToolbarContent>
              <ToolbarToggleGroup toggleIcon={<RhUiFilterFillIcon />} breakpoint="2xl">
                <ProjectFilter />
                <BareMetalPowerStateFilter
                  selected={powerStateFilters}
                  onTogglePowerState={togglePowerStateFilter}
                  onClearPowerStates={clearPowerStateFilter}
                />
                <BareMetalInstanceTypeFilter
                  selected={instanceTypeFilters}
                  instanceTypes={instanceTypes?.items}
                  isLoading={instanceTypesLoading}
                  loadError={instanceTypesError}
                  onToggleInstanceType={toggleInstanceTypeFilter}
                  onClearInstanceTypes={clearInstanceTypeFilter}
                />
                <DiskImageFilter
                  selected={diskImageFilters}
                  diskImages={diskImages}
                  isLoading={diskImagesLoading}
                  loadError={diskImagesError}
                  onToggleDiskImage={toggleDiskImageFilter}
                  onClearDiskImages={clearDiskImageFilters}
                />
              </ToolbarToggleGroup>
              <ToolbarFilter
                categoryName={t('Search')}
                labels={search ? [search] : undefined}
                deleteLabel={() => setSearch('')}
              >
                <DebounceSearchInput
                  placeholder={t('Search by name')}
                  value={search}
                  onChange={(v) => setSearch(v)}
                  aria-label={t('Search by name')}
                  resetKey={searchResetKey}
                />
              </ToolbarFilter>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={BARE_METAL_LIST_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </Toolbar>
        </StackItem>
        <StackItem>
          <ListPageBody isLoading={isLoading} error={instancesError}>
            {showEmptyState ? (
              emptyState
            ) : viewType === 'cards' ? (
              <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
                {instances.map((instance) => (
                  <GalleryItem key={instance.id}>
                    <BareMetalInstanceCard instance={instance} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <BareMetalTable instances={instances} />
            )}
          </ListPageBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};
