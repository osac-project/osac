import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Content } from '@patternfly/react-core';
import type { Meta, StoryObj } from '@storybook/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';

import {
  Capabilities,
  ComputeInstanceSchema,
  ComputeInstanceState,
  ServiceTier,
} from '@osac/types';

import { ApiProvider } from '../../api/api-context';
import { SessionProvider } from '../../hooks/use-session';
import { VmListPage } from '../../pages/tenant/VmListPage';
import { createMockConnectTransport } from '../../test-utils/createMockConnectTransport';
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

const VmListStory = () => {
  const [transport] = useState(() => createMockConnectTransport({ computeInstances: vms }));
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
        <SessionProvider role="tenant-user" username="tenant-user" tenantId="tenant-1">
          <ToastProvider>
            <div className="pf-v6-u-p-lg pf-v6-u-pb-0">
              <Content component="p">
                <strong>VM is the reference.</strong> The VM list page is the reference
                implementation for tenant-scoped list pages and their card/table pattern.
              </Content>
            </div>
            <VmListPage />
          </ToastProvider>
        </SessionProvider>
      </QueryClientProvider>
    </ApiProvider>
  );
};

const meta = {
  title: 'ListPage',
  parameters: {
    layout: 'fullscreen',
  },
  render: () => <VmListStory />,
} satisfies Meta;

export default meta;
type Story = StoryObj<typeof meta>;

/** Tenant user view of the real VM list page, backed by mocked API data. */
export const TenantUser: Story = {
  name: 'Tenant user',
};
