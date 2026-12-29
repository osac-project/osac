/** Role-based sidebar navigation (sectioned NavGroup layout). Nav icons: shellNavIcon in @osac/ui-components/icons */
import type { TFunction } from 'i18next';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';

export const isNavSection = (row: NavRow): row is NavSection => row.kind === 'section';
export const isNavLink = (row: NavRow): row is NavLink => row.kind === 'link';

export type NavLink = {
  kind: 'link';
  id: string;
  label: string;
  path: string;
  service?: ServiceTier;
};

export type NavSection = {
  kind: 'section';
  id: string;
  label: string;
  children: NavLink[];
};

export type NavRow = NavSection | NavLink;

export const filterNavRowsByServices = (
  rows: NavRow[],
  enabledServices: readonly ServiceTier[],
): NavRow[] =>
  rows.flatMap((row): NavRow[] => {
    if (!isNavSection(row)) {
      return row.service && !enabledServices.includes(row.service) ? [] : [row];
    }

    const children = row.children.filter(
      (child) => !child.service || enabledServices.includes(child.service),
    );
    return children.length > 0 ? [{ ...row, children }] : [];
  });

const getIdpLinks = (t: TFunction): NavRow[] => [
  { kind: 'link', id: 'idp', label: t('Identity providers'), path: '/tenant/identity-provider' },
  { kind: 'link', id: 'role-bindings', label: t('Role Bindings'), path: '/tenant/role-binding' },
];

const getIdpManagerNav = (t: TFunction): NavRow[] => [...getIdpLinks(t), getSecretsNav(t)];

const getAdminNav = (t: TFunction): NavRow[] => [
  getCatalogNav(t),
  {
    kind: 'section',
    id: 'nav-administration',
    label: t('Administration'),
    children: [
      { kind: 'link', id: 'tenant', label: t('Tenants'), path: '/admin/tenants' },
      { kind: 'link', id: 'quotas', label: t('Quotas'), path: '/admin/quotas' },
      { kind: 'link', id: 'billing', label: t('Billing'), path: '/admin/billing' },
      {
        kind: 'link',
        id: 'notifications',
        label: t('Notifications'),
        path: '/admin/notifications',
      },
    ],
  },
  {
    kind: 'section',
    id: 'nav-admin-storage',
    label: t('Storage'),
    children: [
      {
        kind: 'link',
        id: 'storage-backends',
        label: t('Storage Backends'),
        path: '/admin/infrastructure/storage/backends',
      },
      {
        kind: 'link',
        id: 'storage-tiers',
        label: t('Storage Tiers'),
        path: '/admin/infrastructure/storage/tiers',
      },
    ],
  },
  {
    kind: 'section',
    id: 'nav-infrastructure',
    label: t('Infrastructure'),
    children: [
      {
        kind: 'link',
        id: 'add-on-operators',
        label: t('Add-on operators'),
        path: '/admin/infrastructure/add-on-operators',
        service: ServiceTier.CAAS,
      },
      {
        kind: 'link',
        id: 'instance-types',
        label: t('Instance types'),
        path: '/admin/infrastructure/instance-types',
        service: ServiceTier.VMAAS,
      },
      {
        kind: 'link',
        id: 'baremetal-instance-types',
        label: t('Bare metal instance types'),
        path: '/admin/infrastructure/baremetal-instance-types',
        service: ServiceTier.BMAAS,
      },
      {
        kind: 'link',
        id: 'disk-images',
        label: t('Disk images'),
        path: '/admin/infrastructure/disk-images',
      },
    ],
  },
  getProviderNetworkNav(t),
  getSecretsNav(t),
];

const getTenantAdminNav = (t: TFunction): NavRow[] => [
  ...getBaseNav(t),
  {
    kind: 'section',
    id: 'nav-administration',
    label: t('Administration'),
    children: [
      { kind: 'link', id: 'quotas', label: t('Quotas'), path: '/quotas' },
      { kind: 'link', id: 'notifications', label: t('Notifications'), path: '/notifications' },
    ],
  },
  getStorageNav(t),
  ...getIdpLinks(t),
  getNetworkNav(t),
  getSecretsNav(t),
];

const getCatalogNav = (t: TFunction): NavRow => ({
  kind: 'link',
  id: 'catalog',
  label: t('Catalog'),
  path: '/catalog',
});

const getSecretsNav = (t: TFunction): NavRow => ({
  kind: 'link',
  id: 'secrets',
  label: t('Secrets'),
  path: '/secrets',
});

const getNotificationsNav = (t: TFunction): NavRow => ({
  kind: 'link',
  id: 'notifications',
  label: t('Notifications'),
  path: '/notifications',
});

const getServicesNav = (t: TFunction): NavRow => ({
  kind: 'section',
  id: 'nav-tenant-services',
  label: t('Services'),
  children: [
    {
      kind: 'link',
      id: 'bare-metal',
      label: t('Bare Metal'),
      path: '/bare-metal',
      service: ServiceTier.BMAAS,
    },
    {
      kind: 'link',
      id: 'clusters',
      label: t('Clusters'),
      path: '/clusters',
      service: ServiceTier.CAAS,
    },
    {
      kind: 'link',
      id: 'compute-vms',
      label: t('Virtual Machines'),
      path: '/vms',
      service: ServiceTier.VMAAS,
    },
  ],
});

const getProjectsNav = (t: TFunction): NavRow => ({
  kind: 'link',
  id: 'projects',
  label: t('Projects'),
  path: '/projects',
});

const getStorageNav = (t: TFunction): NavRow => ({
  kind: 'section',
  id: 'nav-tenant-storage',
  label: t('Storage'),
  children: [{ kind: 'link', id: 'volumes', label: t('Volumes'), path: '/storage/volumes' }],
});

const getProviderNetworkNav = (t: TFunction): NavRow => ({
  kind: 'section',
  id: 'nav-tenant-networking',
  label: t('Networking'),
  children: [
    {
      kind: 'link',
      id: 'external-ip-pools',
      label: t('External IP pools'),
      path: '/admin/infrastructure/external-ip-pools',
    },
  ],
});

const getNetworkNav = (t: TFunction): NavRow => ({
  kind: 'section',
  id: 'nav-tenant-networking',
  label: t('Networking'),
  children: [
    {
      kind: 'link',
      id: 'virtual-networks',
      label: t('Virtual networks'),
      path: '/networking/virtual-networks',
    },
    {
      kind: 'link',
      id: 'subnets',
      label: t('Subnets'),
      path: '/networking/subnets',
    },
    {
      kind: 'link',
      id: 'security-groups',
      label: t('Security groups'),
      path: '/networking/security-groups',
    },
    {
      kind: 'link',
      id: 'external-ips',
      label: t('External IPs'),
      path: '/networking/external-ips',
    },
    {
      kind: 'link',
      id: 'nat-gateways',
      label: t('NAT gateways'),
      path: '/networking/nat-gateways',
    },
  ],
});

const getBaseNav = (t: TFunction): NavRow[] => [
  getCatalogNav(t),
  getServicesNav(t),
  getProjectsNav(t),
];

export const navRowsForRole = (
  role: UserRole,
  t: TFunction,
  enabledServices: readonly ServiceTier[],
): NavRow[] => {
  let rows: NavRow[];

  if (role === 'admin') {
    rows = getAdminNav(t);
  } else if (role === 'tenant-idp-manager') {
    rows = getIdpManagerNav(t);
  } else if (role === 'tenant-admin') {
    rows = getTenantAdminNav(t);
  } else {
    // 'tenant-user'
    rows = [...getBaseNav(t), getNetworkNav(t), getSecretsNav(t), getNotificationsNav(t)];
  }

  return filterNavRowsByServices(rows, enabledServices);
};
