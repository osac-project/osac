import {
  BareMetalInstanceCatalogItems,
  BareMetalInstanceTypes,
  ClusterCatalogItems,
  ComputeInstanceCatalogItems,
  DiskImages,
} from '@osac/types';

import { useGetResource } from '../../../api/use-resource';
import type { BareMetalCatalogItemEditResources } from '../../BareMetalInstanceCatalogItem/CreateWizard/values';
import {
  bareMetalDiskImageReferenceFromPolicy,
  bareMetalInstanceTypeReferenceFromPolicy,
} from '../../catalog/bareMetalCatalogItemResourceDisplay';
import { type CatalogItemKind } from '../../catalog/catalogItemDisplay.ts';

export const useCatalogItemByKind = (kind: CatalogItemKind | undefined, id: string) => {
  const vm = useGetResource(ComputeInstanceCatalogItems, { id }, { enabled: kind === 'vm' });
  const cluster = useGetResource(ClusterCatalogItems, { id }, { enabled: kind === 'cluster' });
  const bm = useGetResource(BareMetalInstanceCatalogItems, { id }, { enabled: kind === 'bm' });

  const bmItem = kind === 'bm' ? bm.data?.object : undefined;
  const instanceTypeId =
    bareMetalInstanceTypeReferenceFromPolicy(bmItem?.fields?.instanceType)?.id ?? '';

  const diskImageId = bareMetalDiskImageReferenceFromPolicy(bmItem?.fields?.diskImage)?.id ?? '';

  const bmInstanceType = useGetResource(
    BareMetalInstanceTypes,
    { id: instanceTypeId },
    { enabled: kind === 'bm' && Boolean(instanceTypeId) },
  );
  const bmDiskImage = useGetResource(
    DiskImages,
    { id: diskImageId },
    { enabled: kind === 'bm' && Boolean(diskImageId) },
  );

  const bmDepsLoading =
    (Boolean(instanceTypeId) && bmInstanceType.isLoading) ||
    (Boolean(diskImageId) && bmDiskImage.isLoading);

  const bareMetalEditResources: BareMetalCatalogItemEditResources | undefined =
    kind === 'bm'
      ? {
          instanceType: bmInstanceType.data?.object,
          diskImage: bmDiskImage.data?.object,
        }
      : undefined;

  switch (kind) {
    case 'vm':
      return { ...vm, data: vm.data?.object, bareMetalEditResources: undefined };
    case 'cluster':
      return { ...cluster, data: cluster.data?.object, bareMetalEditResources: undefined };
    case 'bm':
      return {
        ...bm,
        data: bm.data?.object,
        isLoading: bm.isLoading || bmDepsLoading,
        isError: bm.isError || bmInstanceType.isError || bmDiskImage.isError,
        error: bm.error ?? bmInstanceType.error ?? bmDiskImage.error,
        refetch: () => {
          void bm.refetch();
          if (instanceTypeId) {
            void bmInstanceType.refetch();
          }
          if (diskImageId) {
            void bmDiskImage.refetch();
          }
        },
        bareMetalEditResources,
      };
    default:
      return {
        data: undefined,
        isLoading: false,
        isError: false,
        error: undefined,
        refetch: () => undefined,
        bareMetalEditResources: undefined,
      };
  }
};
