import type { TFunction } from 'i18next';

import {
  BareMetalInstanceCatalogItem,
  BareMetalInstanceCatalogItems,
  ClusterCatalogItem,
  ClusterCatalogItems,
  ComputeInstanceCatalogItem,
  ComputeInstanceCatalogItems,
  ServiceTier,
} from '@osac/types';

export const CATALOG_ITEMS_VIEW_KEY = 'catalog-items';
export const PUBLISHED_FILTER_PARAM = 'published';
export const TENANT_FILTER_PARAM = 'tenant';

export const isCatalogItemKind = (value: string | undefined): value is CatalogItemKind =>
  value === 'vm' || value === 'cluster' || value === 'bm';

export type CatalogItemKind = 'vm' | 'bm' | 'cluster';

const CATALOG_SERVICE_TIER_PRIORITY: ServiceTier[] = [
  ServiceTier.BMAAS,
  ServiceTier.CAAS,
  ServiceTier.VMAAS,
];

export const catalogKindForServiceTier = (tier: ServiceTier): CatalogItemKind | undefined => {
  switch (tier) {
    case ServiceTier.BMAAS:
      return 'bm';
    case ServiceTier.CAAS:
      return 'cluster';
    case ServiceTier.VMAAS:
      return 'vm';
    default:
      return undefined;
  }
};

export const catalogCreateLabelForKind = (kind: CatalogItemKind, t: TFunction): string => {
  switch (kind) {
    case 'bm':
      return t('Create bare metal catalog item');
    case 'cluster':
      return t('Create cluster catalog item');
    case 'vm':
      return t('Create VM catalog item');
  }
};

export const enabledCatalogCreateKinds = (enabledServices: ServiceTier[]): CatalogItemKind[] =>
  CATALOG_SERVICE_TIER_PRIORITY.filter((tier) => enabledServices.includes(tier))
    .map((tier) => catalogKindForServiceTier(tier))
    .filter((kind): kind is CatalogItemKind => kind !== undefined);

export type CatalogItem =
  | ClusterCatalogItem
  | BareMetalInstanceCatalogItem
  | ComputeInstanceCatalogItem;

export const catalogItemTypeBadgeLabel = (kind: CatalogItem, t: TFunction): string => {
  switch (kind.$typeName) {
    case 'osac.public.v1.ComputeInstanceCatalogItem':
      return t('Virtual Machine');
    case 'osac.public.v1.BareMetalInstanceCatalogItem':
      return t('Bare Metal');
    case 'osac.public.v1.ClusterCatalogItem':
      return t('Cluster');
    default:
      return t('Unknown');
  }
};

export const getCatalogItemKind = (kind: CatalogItem): CatalogItemKind | undefined => {
  switch (kind.$typeName) {
    case 'osac.public.v1.ComputeInstanceCatalogItem':
      return 'vm';
    case 'osac.public.v1.BareMetalInstanceCatalogItem':
      return 'bm';
    case 'osac.public.v1.ClusterCatalogItem':
      return 'cluster';
    default:
      return undefined;
  }
};

export const selectCatalogItemValue = <TVm, TBm, TCluster>(
  item: CatalogItem,
  values: { vm: TVm; bm: TBm; cluster: TCluster },
): TVm | TBm | TCluster => {
  switch (item.$typeName) {
    case 'osac.public.v1.ComputeInstanceCatalogItem':
      return values.vm;
    case 'osac.public.v1.BareMetalInstanceCatalogItem':
      return values.bm;
    case 'osac.public.v1.ClusterCatalogItem':
      return values.cluster;
  }
};

export const searchableCatalogItemText = (item: CatalogItem): string => {
  const labels = item.metadata?.labels ?? {};

  return [item.metadata?.name, ...Object.entries(labels).map(([key, value]) => `${key} ${value}`)]
    .filter(Boolean)
    .join(' ')
    .toLowerCase();
};

export const filterCatalogItemsBySearch = (items: CatalogItem[], search: string): CatalogItem[] => {
  const searchTerm = search.trim().toLowerCase();
  if (!searchTerm) {
    return items;
  }
  return items.filter((item) => searchableCatalogItemText(item).includes(searchTerm));
};

export const PUBLISHED_FILTER_VALUES = ['published', 'unpublished'] as const;

export type CatalogPublishedFilter = (typeof PUBLISHED_FILTER_VALUES)[number];

export const isCatalogPublishedFilter = (value: string): value is CatalogPublishedFilter =>
  PUBLISHED_FILTER_VALUES.includes(value as CatalogPublishedFilter);

export const GLOBAL_TENANT_VALUE = 'shared';

export const catalogItemListPathForKind = (kind: CatalogItemKind): string => {
  switch (kind) {
    case 'vm':
      return '/catalog/vms';
    case 'cluster':
      return '/catalog/clusters';
    case 'bm':
      return '/catalog/bare-metal';
  }
};

export const getCatalogCreateActionPath = (item: CatalogItem): string => {
  const kind = getCatalogItemKind(item);
  return kind ? `${catalogItemListPathForKind(kind)}/${item.id}/launch` : '#';
};

export const catalogItemListPath = (item: CatalogItem): string => {
  const kind = getCatalogItemKind(item);
  return kind ? catalogItemListPathForKind(kind) : '/catalog';
};

export const catalogItemDetailsPath = (item: CatalogItem): string => {
  const listPath = catalogItemListPath(item);
  return listPath === '/catalog' ? '#' : `${listPath}/${item.id}`;
};

export const catalogItemEditPath = (item: CatalogItem): string => {
  const kind = getCatalogItemKind(item);
  return kind ? `/catalog/${kind}/${item.id}/edit` : '#';
};

export const getCatalogItemRef = (catalogItemKind: CatalogItemKind) => {
  switch (catalogItemKind) {
    case 'vm':
      return ComputeInstanceCatalogItems;
    case 'cluster':
      return ClusterCatalogItems;
    case 'bm':
      return BareMetalInstanceCatalogItems;
  }
};

export type CatalogItemListResultData = {
  items: CatalogItem[];
  total: number;
};

export const isCatalogItemList = (value: unknown): value is CatalogItemListResultData =>
  value !== null && typeof value === 'object' && 'items' in value && Array.isArray(value.items);
