import { describe, expect, it } from 'vitest';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { tIdentity } from '@osac/ui-components/test-utils/i18n';

import { NavLink, NavSection, isNavLink, isNavSection, navRowsForRole } from './shellNav';

const nonIdpRoles: UserRole[] = ['tenant-admin', 'tenant-user'];
const allServices: ServiceTier[] = [ServiceTier.CAAS, ServiceTier.BMAAS, ServiceTier.VMAAS];

const findLink = (role: UserRole, linkId: string): NavLink | undefined =>
  navRowsForRole(role, tIdentity, allServices).find(
    (row) => isNavLink(row) && row.id === linkId,
  ) as NavLink | undefined;

const findSection = (role: UserRole, sectionId: string): NavSection | undefined =>
  navRowsForRole(role, tIdentity, allServices).find(
    (row) => isNavSection(row) && row.id === sectionId,
  ) as NavSection | undefined;

const servicesChildren = (role: UserRole) =>
  findSection(role, 'nav-tenant-services')?.children ?? [];

describe('navRowsForRole', () => {
  it('includes Virtual Machines, Clusters, and Bare Metal under Services for tenant roles', () => {
    for (const role of nonIdpRoles) {
      expect(servicesChildren(role)).toEqual([
        {
          kind: 'link',
          id: 'bare-metal',
          label: 'Bare Metal',
          path: '/bare-metal',
          service: ServiceTier.BMAAS,
        },
        {
          kind: 'link',
          id: 'clusters',
          label: 'Clusters',
          path: '/clusters',
          service: ServiceTier.CAAS,
        },
        {
          kind: 'link',
          id: 'compute-vms',
          label: 'Virtual Machines',
          path: '/vms',
          service: ServiceTier.VMAAS,
        },
      ]);
    }
    expect(servicesChildren('tenant-idp-manager')).toEqual([]);
  });

  it('removes unavailable service links and empty service sections', () => {
    const rows = navRowsForRole('tenant-user', tIdentity, [ServiceTier.CAAS]);

    expect(rows).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ id: 'catalog' }),
        expect.objectContaining({
          id: 'nav-tenant-services',
          children: [expect.objectContaining({ id: 'clusters', service: ServiceTier.CAAS })],
        }),
      ]),
    );
    expect(
      navRowsForRole('tenant-user', tIdentity, []).some(
        (row) => isNavSection(row) && row.id === 'nav-tenant-services',
      ),
    ).toBe(false);
  });

  it.each([
    { service: ServiceTier.CAAS, linkId: 'clusters' },
    { service: ServiceTier.VMAAS, linkId: 'compute-vms' },
    { service: ServiceTier.BMAAS, linkId: 'bare-metal' },
  ])('keeps only the enabled $service service link', ({ service, linkId }) => {
    const services = navRowsForRole('tenant-user', tIdentity, [service]).find(
      (row) => isNavSection(row) && row.id === 'nav-tenant-services',
    );

    expect(services).toEqual(
      expect.objectContaining({
        children: [expect.objectContaining({ id: linkId, service })],
      }),
    );
  });

  it('does not create a MaaS navigation surface', () => {
    const rows = navRowsForRole('tenant-user', tIdentity, [ServiceTier.MAAS]);

    expect(rows.some((row) => isNavSection(row) && row.id === 'nav-tenant-services')).toBe(false);
    expect(rows).toEqual(expect.arrayContaining([expect.objectContaining({ id: 'catalog' })]));
  });

  it('excludes Services section for admin (cloud-provider-admin) role', () => {
    expect(findSection('admin', 'nav-tenant-services')).toBeUndefined();
  });

  it('includes Catalog and Projects for tenant-admin and tenant roles but not IDP manager', () => {
    for (const role of [...nonIdpRoles] as UserRole[]) {
      expect(findLink(role, 'catalog')).toBeDefined();
      expect(findLink(role, 'projects')).toBeDefined();
    }

    expect(findLink('admin', 'catalog')).toBeDefined();
    expect(findLink('admin', 'projects')).toBeUndefined();

    expect(findLink('tenant-idp-manager', 'catalog')).toBeUndefined();
    expect(findLink('tenant-idp-manager', 'projects')).toBeUndefined();
  });

  it('includes Notifications for tenant-admin and tenant-user but not IDP manager', () => {
    const tenantAdminSection = findSection('tenant-admin', 'nav-administration');
    expect(tenantAdminSection?.children).toContainEqual({
      kind: 'link',
      id: 'notifications',
      label: 'Notifications',
      path: '/notifications',
    });

    expect(findLink('tenant-user', 'notifications')).toEqual({
      kind: 'link',
      id: 'notifications',
      label: 'Notifications',
      path: '/notifications',
    });

    expect(findLink('tenant-idp-manager', 'notifications')).toBeUndefined();

    const allRowsForIdp = navRowsForRole('tenant-idp-manager', tIdentity, allServices);
    const flatten = (rows: unknown[]): Array<{ id?: string }> =>
      rows.flatMap((row) => {
        const r = row as { id?: string; children?: unknown[] };
        if (r.children) {
          return flatten(r.children);
        }
        return r;
      });
    expect(flatten(allRowsForIdp).some((row) => row.id === 'notifications')).toBe(false);
  });

  it('includes all tenant networking links for tenant roles', () => {
    for (const role of nonIdpRoles) {
      expect(findSection(role, 'nav-tenant-networking')?.children).toEqual([
        {
          kind: 'link',
          id: 'virtual-networks',
          label: 'Virtual networks',
          path: '/networking/virtual-networks',
        },
        {
          kind: 'link',
          id: 'subnets',
          label: 'Subnets',
          path: '/networking/subnets',
        },
        {
          kind: 'link',
          id: 'security-groups',
          label: 'Security groups',
          path: '/networking/security-groups',
        },
        {
          kind: 'link',
          id: 'external-ips',
          label: 'External IPs',
          path: '/networking/external-ips',
        },
        {
          kind: 'link',
          id: 'nat-gateways',
          label: 'NAT gateways',
          path: '/networking/nat-gateways',
        },
      ]);
    }

    expect(findSection('admin', 'nav-tenant-networking')?.children).toEqual([
      {
        kind: 'link',
        id: 'external-ip-pools',
        label: 'External IP pools',
        path: '/admin/infrastructure/external-ip-pools',
      },
    ]);

    const networking = findSection('tenant-idp-manager', 'nav-tenant-networking');
    expect(networking).toBeUndefined();
  });

  it('Administration section shows up for admin and tenant admin only', () => {
    expect(findSection('admin', 'nav-administration')).toBeDefined();
    expect(findSection('tenant-admin', 'nav-administration')).toBeDefined();
    for (const role of ['tenant-user', 'tenant-idp-manager'] as UserRole[]) {
      expect(findSection(role, 'nav-administration')).toBeUndefined();
    }
  });

  it('includes Tenants, Quotas, Billing, and Notifications under Administration for admin role', () => {
    expect(findSection('admin', 'nav-administration')?.children).toEqual([
      { kind: 'link', id: 'tenant', label: 'Tenants', path: '/admin/tenants' },
      { kind: 'link', id: 'quotas', label: 'Quotas', path: '/admin/quotas' },
      { kind: 'link', id: 'billing', label: 'Billing', path: '/admin/billing' },
      {
        kind: 'link',
        id: 'notifications',
        label: 'Notifications',
        path: '/admin/notifications',
      },
    ]);
  });

  it('Infrastructure section shows up only for admin role and contains instance types, bare metal instance types, and disk images', () => {
    expect(findSection('admin', 'nav-infrastructure')).toEqual({
      kind: 'section',
      id: 'nav-infrastructure',
      label: 'Infrastructure',
      children: [
        {
          kind: 'link',
          id: 'add-on-operators',
          label: 'Add-on operators',
          path: '/admin/infrastructure/add-on-operators',
          service: ServiceTier.CAAS,
        },
        {
          kind: 'link',
          id: 'instance-types',
          label: 'Instance types',
          path: '/admin/infrastructure/instance-types',
          service: ServiceTier.VMAAS,
        },
        {
          kind: 'link',
          id: 'baremetal-instance-types',
          label: 'Bare metal instance types',
          path: '/admin/infrastructure/baremetal-instance-types',
          service: ServiceTier.BMAAS,
        },
        {
          kind: 'link',
          id: 'disk-images',
          label: 'Disk images',
          path: '/admin/infrastructure/disk-images',
        },
      ],
    });
    for (const role of ['tenant-user', 'tenant-admin', 'tenant-idp-manager'] as UserRole[]) {
      expect(findSection(role, 'nav-infrastructure')).toBeUndefined();
    }
  });

  it('admin Storage section is standalone with Storage Backends and Storage Tiers links', () => {
    expect(findSection('admin', 'nav-admin-storage')).toEqual({
      kind: 'section',
      id: 'nav-admin-storage',
      label: 'Storage',
      children: [
        {
          kind: 'link',
          id: 'storage-backends',
          label: 'Storage Backends',
          path: '/admin/infrastructure/storage/backends',
        },
        {
          kind: 'link',
          id: 'storage-tiers',
          label: 'Storage Tiers',
          path: '/admin/infrastructure/storage/tiers',
        },
      ],
    });
    for (const role of ['tenant-user', 'tenant-admin', 'tenant-idp-manager'] as UserRole[]) {
      expect(findSection(role, 'nav-admin-storage')).toBeUndefined();
    }
  });

  it('includes Storage section with Volumes link only for tenant-admin', () => {
    const storage = findSection('tenant-admin', 'nav-tenant-storage');
    expect(storage).toBeDefined();
    expect(storage?.children).toEqual([
      { kind: 'link', id: 'volumes', label: 'Volumes', path: '/storage/volumes' },
    ]);
  });

  it('excludes tenant Storage section for tenant-user', () => {
    expect(findSection('tenant-user', 'nav-tenant-storage')).toBeUndefined();
  });

  it('excludes tenant Storage section for admin role', () => {
    expect(findSection('admin', 'nav-tenant-storage')).toBeUndefined();
  });

  it('excludes tenant Storage section for IDP manager', () => {
    expect(findSection('tenant-idp-manager', 'nav-tenant-storage')).toBeUndefined();
  });

  it('IDP sections show for tenant-idp-manager and tenant-admin', () => {
    for (const role of ['tenant-idp-manager', 'tenant-admin'] as UserRole[]) {
      expect(findLink(role, 'idp')).toBeDefined();
      expect(findLink(role, 'role-bindings')).toBeDefined();
    }

    const catalogLink = findLink('tenant-idp-manager', 'catalog');
    expect(catalogLink).toBeUndefined();
  });
});
