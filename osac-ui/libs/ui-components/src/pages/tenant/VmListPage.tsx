import { useMemo, useState } from 'react';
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
  ToolbarToggleGroup,
} from '@patternfly/react-core';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';

import { ComputeInstance, ComputeInstances, DiskImages, InstanceTypes } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { diskImageListRequestFilter } from '@osac/ui-components/components/DiskImage/disk-image';
import DiskImageFilter from '@osac/ui-components/components/DiskImage/DiskImageFilter';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import {
  buildVmListFilter,
  isVmPowerStateFilter,
} from '@osac/ui-components/components/vm/ListPage/vm-list-filter';
import VmInstanceCard from '@osac/ui-components/components/vm/ListPage/VmInstanceCard';
import VmInstanceTypeFilter from '@osac/ui-components/components/vm/ListPage/VmInstanceTypeFilter';
import VmPowerStateFilter from '@osac/ui-components/components/vm/ListPage/VmPowerStateFilter';
import { VmTable } from '@osac/ui-components/components/vm/ListPage/VmTable';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const POWER_STATE_FILTER_PARAM = 'powerState';
const INSTANCE_TYPE_FILTER_PARAM = 'instanceType';
export const DISK_IMAGE_FILTER_PARAM = 'diskImage';

const VM_LIST_VIEW_KEY = 'vm-list';

const FILTER_PARAMS = [
  PROJECT_FILTER_PARAM,
  POWER_STATE_FILTER_PARAM,
  INSTANCE_TYPE_FILTER_PARAM,
  DISK_IMAGE_FILTER_PARAM,
];

const EMPTY_VMS: ComputeInstance[] = [];

export const VmListPage = () => {
  const { t } = useTranslation();
  const { projects, setProjects } = useSession();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [powerStateFilter, togglePowerStateFilter, clearPowerStateFilter] = useArrayPageFilter(
    POWER_STATE_FILTER_PARAM,
    isVmPowerStateFilter,
  );
  const [diskImageFilters, toggleDiskImageFilter, clearDiskImageFilters] = useArrayPageFilter(
    DISK_IMAGE_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );
  const [instanceTypeFilter, toggleInstanceTypeFilter, clearInstanceTypeFilter] =
    useArrayPageFilter(INSTANCE_TYPE_FILTER_PARAM, isNonEmptyArrayPageFilterValue);

  const {
    data: instanceTypes,
    isLoading: instanceTypesLoading,
    error: instanceTypesError,
  } = useListResource(InstanceTypes);

  const {
    data: diskImageData,
    isLoading: diskImagesLoading,
    error: diskImagesError,
  } = useListResource(DiskImages, {
    filter: diskImageListRequestFilter({}),
  });
  const diskImages = useMemo(() => diskImageData?.items ?? [], [diskImageData?.items]);

  const [viewType] = useViewType(VM_LIST_VIEW_KEY);

  const projectFilter = useProjectFilterQuery<ComputeInstance>();

  const listFilter = useMemo(
    () =>
      buildVmListFilter(projectFilter, {
        search,
        powerStates: powerStateFilter,
        instanceTypes: instanceTypeFilter,
        diskImages: diskImageFilters,
      }),
    [diskImageFilters, instanceTypeFilter, powerStateFilter, search, projectFilter],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data: vmResponse,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(ComputeInstances, {
    filter: listFilter,
    limit: limit,
    offset,
  });

  const vms = vmResponse?.items ?? EMPTY_VMS;
  const isLoading = dataLoading || isPlaceholderData;
  const total = vmResponse?.total ?? 0;

  const isFiltered = Boolean(
    search ||
    projects.length ||
    powerStateFilter.length ||
    instanceTypeFilter.length ||
    diskImageFilters.length,
  );
  const showEmptyState = !isLoading && !error && vms.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey, setProjects);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No virtual machines found')} headingLevel="h2">
      <EmptyStateBody>{t('No virtual machines are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No virtual machines match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, power state, instance type, disk image, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Virtual machines')}
      description={t('Monitor and manage virtual machine instances across all projects.')}
      error={error}
      actions={
        <CreateButton service={ComputeInstances} to="/vms/create">
          {t('Create virtual machine')}
        </CreateButton>
      }
    >
      <Stack>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarToggleGroup toggleIcon={<RhUiFilterFillIcon />} breakpoint="2xl">
                <ProjectFilter />
                <VmPowerStateFilter
                  selected={powerStateFilter}
                  onToggle={togglePowerStateFilter}
                  onClear={clearPowerStateFilter}
                />
                <VmInstanceTypeFilter
                  selected={instanceTypeFilter}
                  instanceTypes={instanceTypes?.items}
                  isLoading={instanceTypesLoading}
                  loadError={instanceTypesError}
                  onToggle={toggleInstanceTypeFilter}
                  onClear={clearInstanceTypeFilter}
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
                  onChange={setSearch}
                  resetKey={searchResetKey}
                  aria-label={t('Filter virtual machines by name')}
                />
              </ToolbarFilter>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={VM_LIST_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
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
              <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
                {vms.map((vm) => (
                  <GalleryItem key={vm.id}>
                    <VmInstanceCard vm={vm} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <VmTable vms={vms} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};
