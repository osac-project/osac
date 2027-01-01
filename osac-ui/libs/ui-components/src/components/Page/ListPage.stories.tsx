import { useState } from 'react';
import type { ReactNode } from 'react';
import { clone, create } from '@bufbuild/protobuf';
import { Page } from '@patternfly/react-core';
import type { Meta, StoryObj } from '@storybook/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';

import {
  Architecture,
  Capabilities,
  ComputeInstanceSchema,
  ComputeInstanceState,
  DiskImageLifecycle,
  DiskImageSchema,
  DiskImagesDeleteResponseSchema,
  DiskImagesUpdateResponseSchema,
  GuestOSFamily,
  InstanceTypeSchema,
  InstanceTypeState,
  ServiceTier,
} from '@osac/types';
import { TenantSchema } from '@osac/types/private';

import { ApiProvider } from '../../api/api-context';
import { SessionProvider } from '../../hooks/use-session';
import { VmListPage } from '../../pages/tenant/VmListPage';
import type { UserRole } from '../../shellTypes';
import {
  type MockApiFixtures,
  type MockTransportOverrides,
  createMockConnectTransport,
} from '../../test-utils/createMockConnectTransport';
import DiskImageListPage from '../DiskImage/DiskImageListPage';
import ToastProvider from '../Toast/ToastProvider';

const timestamp = (iso: string) => ({
  seconds: BigInt(Math.floor(Date.parse(iso) / 1000)),
  nanos: 0,
});

const vms = [
  create(ComputeInstanceSchema, {
    id: 'vm-fedora-workstation',
    metadata: {
      name: 'fedora-workstation',
      project: 'Default',
      creationTimestamp: timestamp('2026-12-01T10:24:00Z'),
    },
    spec: {
      instanceType: { id: 'standard-2', name: 'standard-2' },
      diskImage: { id: 'fedora-41', name: 'fedora-41' },
    },
    status: {
      state: ComputeInstanceState.RUNNING,
      externalIpAddress: '192.168.101.24',
    },
  }),
  create(ComputeInstanceSchema, {
    id: 'vm-rhel-builder',
    metadata: {
      name: 'rhel-builder',
      project: 'AI Research',
      creationTimestamp: timestamp('2026-12-03T14:05:00Z'),
    },
    spec: {
      instanceType: { id: 'standard-4', name: 'standard-4' },
      diskImage: { id: 'rhel-9.5', name: 'rhel-9.5' },
    },
    status: {
      state: ComputeInstanceState.STARTING,
    },
  }),
  create(ComputeInstanceSchema, {
    id: 'vm-windows-test',
    metadata: {
      name: 'windows-test',
      project: 'Edge',
      creationTimestamp: timestamp('2026-12-06T09:40:00Z'),
    },
    spec: {
      instanceType: { id: 'standard-2', name: 'standard-2' },
      diskImage: { id: 'windows-server-2025', name: 'windows-server-2025' },
    },
    status: {
      state: ComputeInstanceState.FAILED,
    },
  }),
];

const instanceTypes = [
  create(InstanceTypeSchema, {
    id: 'standard-2',
    metadata: { name: 'standard-2' },
    spec: { vcpus: 2, memoryGib: 4, state: InstanceTypeState.ACTIVE },
  }),
  create(InstanceTypeSchema, {
    id: 'standard-4',
    metadata: { name: 'standard-4' },
    spec: { vcpus: 4, memoryGib: 8, state: InstanceTypeState.ACTIVE },
  }),
];

const diskImages = [
  create(DiskImageSchema, { id: 'fedora-41', metadata: { name: 'fedora-41' } }),
  create(DiskImageSchema, { id: 'rhel-9.5', metadata: { name: 'rhel-9.5' } }),
  create(DiskImageSchema, {
    id: 'windows-server-2025',
    metadata: { name: 'windows-server-2025' },
  }),
];

const adminDiskImages = [
  create(DiskImageSchema, {
    id: 'fedora-41',
    metadata: {
      name: 'fedora-41',
      tenant: 'shared',
      creationTimestamp: timestamp('2026-11-20T08:15:00Z'),
    },
    spec: {
      sourceRef: 'quay.io/osac/fedora-41:latest',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.AMD64, Architecture.ARM64],
      lifecycle: DiskImageLifecycle.AVAILABLE,
    },
  }),
  create(DiskImageSchema, {
    id: 'rhel-9.5',
    metadata: {
      name: 'rhel-9.5',
      tenant: 'tenant-1',
      creationTimestamp: timestamp('2026-12-02T11:30:00Z'),
    },
    spec: {
      sourceRef: 'quay.io/osac/rhel-9.5:latest',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.AMD64, Architecture.S390X],
      lifecycle: DiskImageLifecycle.AVAILABLE,
    },
  }),
  create(DiskImageSchema, {
    id: 'windows-server-2025',
    metadata: {
      name: 'windows-server-2025',
      tenant: 'shared',
      creationTimestamp: timestamp('2026-10-14T16:45:00Z'),
    },
    spec: {
      sourceRef: 'quay.io/osac/windows-server-2025:latest',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
      architecture: [Architecture.AMD64],
      lifecycle: DiskImageLifecycle.DEPRECATED,
    },
  }),
  create(DiskImageSchema, {
    id: 'centos-stream-9',
    metadata: {
      name: 'centos-stream-9',
      tenant: 'shared',
      creationTimestamp: timestamp('2026-08-03T09:00:00Z'),
    },
    spec: {
      sourceRef: 'quay.io/osac/centos-stream-9:latest',
      guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      architecture: [Architecture.AMD64],
      lifecycle: DiskImageLifecycle.OBSOLETE,
    },
  }),
];

const adminTenants = [
  create(TenantSchema, {
    id: 'tenant-1',
    metadata: { name: 'Acme Corp' },
    spec: { domains: ['acme.example.com'] },
  }),
];

interface StoryProvidersProps {
  fixtures: MockApiFixtures;
  overrides?: MockTransportOverrides;
  role: UserRole;
  username: string;
  tenantId: string;
  children: ReactNode;
}

/** Story harness: mocked API, session, toasts and the PatternFly Page frame. */
const StoryProviders = ({
  fixtures,
  overrides,
  role,
  username,
  tenantId,
  children,
}: StoryProvidersProps) => {
  const [transport] = useState(() => createMockConnectTransport(fixtures, overrides));
  const [queryClient] = useState(() => {
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false, refetchOnWindowFocus: false, refetchInterval: false },
      },
    });
    client.setQueryData([Capabilities.typeName, 'get', {}], {
      enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS],
    });
    return client;
  });

  return (
    <ApiProvider transport={transport}>
      <QueryClientProvider client={queryClient}>
        <SessionProvider role={role} username={username} tenantId={tenantId}>
          <ToastProvider>
            <Page sidebar={null}>{children}</Page>
          </ToastProvider>
        </SessionProvider>
      </QueryClientProvider>
    </ApiProvider>
  );
};

const VmListStory = () => (
  <StoryProviders
    role="tenant-user"
    username="tenant-user"
    tenantId="tenant-1"
    fixtures={{ computeInstances: vms, instanceTypes, diskImages }}
  >
    <VmListPage />
  </StoryProviders>
);

const DiskImageListStory = () => {
  const [{ fixtures, overrides }] = useState(() => {
    const images = adminDiskImages.map((image) => clone(DiskImageSchema, image));
    return {
      fixtures: { diskImages: images, tenants: adminTenants } satisfies MockApiFixtures,
      overrides: {
        onDiskImageUpdate: (req) => {
          const image = images.find((item) => item.id === req.object?.id);
          const lifecycle = req.object?.spec?.lifecycle;
          // Lifecycle actions send a partial update, so only the transitioned
          // lifecycle is applied; the stored image keeps every other field.
          if (image?.spec && lifecycle !== undefined) {
            image.spec.lifecycle = lifecycle;
          }
          return create(DiskImagesUpdateResponseSchema, { object: image ?? req.object });
        },
        onDiskImageDelete: (req) => {
          const index = images.findIndex((item) => item.id === req.id);
          if (index !== -1) {
            images.splice(index, 1);
          }
          return create(DiskImagesDeleteResponseSchema);
        },
      } satisfies MockTransportOverrides,
    };
  });

  return (
    <StoryProviders
      role="admin"
      username="admin"
      tenantId="shared"
      fixtures={fixtures}
      overrides={overrides}
    >
      <DiskImageListPage />
    </StoryProviders>
  );
};

const meta = {
  title: 'ListPage',
  tags: ['autodocs'],
  parameters: {
    layout: 'padded',
    docs: {
      description: {
        component: `**Golden-pattern list pages.** Every list page follows the
same shape. The **tenant user** manages their own resources; the VM list page
is the reference for tenant-scoped lists. The **cloud provider admin**
(admin role) manages platform infrastructure for all tenants; the disk images
list page is the reference for admin-scoped lists with a resource lifecycle.

The stories render the pages inside a PatternFly \`Page\` wrapper, which the
application shell normally provides.

Shared reference behavior:

- **Two views:** the toolbar view switcher toggles the same list between card
  and table view.
- **Card header:** the resource-type icon sits on the left; the status label
  and the actions menu sit on the right.
- **Name:** links to the resource details page in both views.
- **Actions menu:** actions follow the resource state; destructive actions are
  styled red and open a confirmation modal.
- **Table view:** the owning scope and Created are the last data columns,
  before the actions menu column.`,
      },
    },
  },
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

export const TenantUser: Story = {
  name: 'Tenant user',
  render: () => <VmListStory />,
  parameters: {
    docs: {
      description: {
        story: `**The tenant user** (tenant-user role) manages their own
virtual machines. The VM list page is the tenant-scoped reference, rendered
against mocked VM data.

- **Card footer:** Project and Created rows.
- **Actions menu:** leads with View details; Delete is styled red and opens a
  confirmation modal.
- **Table view:** Name, Status, Instance type, Disk image, External IP,
  Project, Created, then the actions menu column.
- **Filters:** search by name or ID, power state, instance type and disk image
  all narrow the list.`,
      },
    },
  },
};

export const CloudProviderAdmin: Story = {
  name: 'Cloud provider admin',
  render: () => <DiskImageListStory />,
  parameters: {
    docs: {
      description: {
        story: `**The cloud provider admin** (admin role) manages platform
infrastructure for all tenants. The disk images list page
(\`/admin/infrastructure/disk-images\`) is the admin-scoped reference,
rendered against mocked disk image data.

- **Lifecycle statuses:** Available, Deprecated and Obsolete, shown as the card
  status label and in the Lifecycle column.
- **Actions menu is lifecycle-driven:**
  - Available: Deprecate, Obsolete
  - Deprecated: Obsolete, Reactivate
  - Obsolete: Deprecate, Reactivate, Delete (red, with confirmation)
- **Show obsolete:** obsolete images are hidden until the toolbar checkbox is
  checked.
- **Card body:** Guest OS family, Architecture and Scope; the footer carries
  Created.
- **Table view:** Name, Lifecycle, Guest OS family, Architecture, Scope,
  Created, then the actions menu column.
- **Scope:** Global for shared images, the tenant name otherwise.
- **Filters:** guest OS family, architecture, lifecycle, scope and search all
  narrow the list.`,
      },
    },
  },
};
