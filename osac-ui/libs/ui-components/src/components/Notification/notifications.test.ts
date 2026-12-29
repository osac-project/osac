import React, { type ReactNode, createElement } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BareMetalInstanceReferenceSchema,
  ClusterReferenceSchema,
  ComputeInstanceReferenceSchema,
  ExternalIPReferenceSchema,
  type Notification,
  NotificationKind,
  type NotificationObjectReference,
  NotificationObjectReferenceSchema,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  Notifications,
  SubnetReferenceSchema,
  UserSchema,
  VirtualNetworkReferenceSchema,
} from '@osac/types';

import {
  ANNOUNCEMENT_TYPE_BROADCAST,
  NEWEST_FIRST_ORDER,
  composeSubscriptionFilter,
  markAllAsReadFilter,
  masterAnnouncementsFilter,
  myRowsListFilter,
  notificationResourcePath,
  notificationsListFilter,
  severityInFilter,
  subscriptionDeliveriesFilter,
} from './notifications';
import { ApiProvider } from '../../api/api-context';
import {
  useCreateResource,
  useDeleteResource,
  useGetResource,
  useListResource,
  useUpdateResource,
} from '../../api/use-resource';
import {
  type MockApiFixtures,
  type MockTransportOverrides,
  type NotificationsCaller,
  createMockConnectTransport,
} from '../../test-utils/createMockConnectTransport';
import { UnauthorizedError } from '../../utils/unauthorizedError';

/** The caller every default fixture row belongs to; tests can pass their own. */
const CALLER: NotificationsCaller = { username: 'alice' };

const makeNotification = (
  id: string,
  kind: NotificationKind = NotificationKind.EVENT,
  state: NotificationState = NotificationState.UNREAD,
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: { name: id, tenant: 'tenant1', creationTimestamp: { seconds: 1n, nanos: 0 } },
    spec: {
      kind,
      state,
      severity: NotificationSeverity.INFO,
      title: id,
      type: 'osac.notification.event.test',
      recipientId: 'alice',
    },
  });

const makeMasterAnnouncement = (
  id: string,
  scope: NotificationScope,
  tenant: string,
  state: NotificationState = NotificationState.UNREAD,
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: { name: id, tenant, creationTimestamp: { seconds: 1n, nanos: 0 } },
    spec: {
      kind: NotificationKind.ANNOUNCEMENT,
      state,
      severity: NotificationSeverity.INFO,
      title: id,
      type: 'osac.notification.announcement.broadcast',
      scope,
      recipientId: '',
    },
  });

const makeWrapper = (transport: ReturnType<typeof createMockConnectTransport>) => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(
      ApiProvider,
      { transport } as React.ComponentProps<typeof ApiProvider>,
      createElement(QueryClientProvider, { client: queryClient }, children),
    );
  return { wrapper, queryClient };
};

const renderWithTransport = <T>(
  hook: () => T,
  fixtures: MockApiFixtures = {},
  overrides: MockTransportOverrides = {},
) => {
  const transport = createMockConnectTransport(
    { notificationsCaller: CALLER, ...fixtures },
    overrides,
  );
  const { wrapper, queryClient } = makeWrapper(transport);
  return { ...renderHook(hook, { wrapper }), queryClient };
};

describe('notificationsListFilter', () => {
  it.each([
    ['no criteria', {}, undefined],
    [
      'kind only',
      { kind: NotificationKind.ANNOUNCEMENT },
      `this.spec.kind == ${NotificationKind.ANNOUNCEMENT}`,
    ],
    [
      'severity list',
      { severity: [NotificationSeverity.WARNING, NotificationSeverity.CRITICAL] },
      `this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    ],
    [
      'state list',
      { state: [NotificationState.UNREAD] },
      `this.spec.state in [${NotificationState.UNREAD}]`,
    ],
    [
      'search contains',
      { search: 'quota' },
      '(this.spec.title.contains("quota") || this.spec.description.contains("quota"))',
    ],
    [
      'search is trimmed',
      { search: '  quota  ' },
      '(this.spec.title.contains("quota") || this.spec.description.contains("quota"))',
    ],
    ['whitespace-only search is ignored', { search: '   ' }, undefined],
    [
      'search escapes quotes and backslashes',
      { search: 'a"b\\c' },
      '(this.spec.title.contains("a\\"b\\\\c") || this.spec.description.contains("a\\"b\\\\c"))',
    ],
    [
      'all combined into a single && string',
      {
        kind: NotificationKind.EVENT,
        severity: [NotificationSeverity.CRITICAL],
        state: [NotificationState.UNREAD, NotificationState.READ],
        search: 'quota',
      },
      `this.spec.kind == ${NotificationKind.EVENT} && this.spec.severity in [${NotificationSeverity.CRITICAL}] && this.spec.state in [${NotificationState.UNREAD}, ${NotificationState.READ}] && (this.spec.title.contains("quota") || this.spec.description.contains("quota"))`,
    ],
  ])('%s', (_name, criteria, expected) => {
    expect(notificationsListFilter(criteria)).toBe(expected);
  });
});

describe('myRowsListFilter', () => {
  it('matches only the given user rows, excluding master announcements', async () => {
    const fixtures = {
      notifications: [
        makeNotification('own-row'),
        makeMasterAnnouncement('platform-master', NotificationScope.PLATFORM, 'shared'),
        create(NotificationSchema, {
          id: 'other-user-row',
          metadata: { name: 'other-user-row' },
          spec: {
            kind: NotificationKind.EVENT,
            state: NotificationState.UNREAD,
            severity: NotificationSeverity.INFO,
            title: 'other-user-row',
            type: 'osac.notification.event.test',
            recipientId: 'bob',
          },
        }),
      ],
    };
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { filter: myRowsListFilter('alice') }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items.map((notification) => notification.id)).toEqual(['own-row']);
    expect(result.current.data?.total).toBe(1);
  });
});

describe('markAllAsReadFilter', () => {
  it("targets only the caller's own unread rows", () => {
    expect(markAllAsReadFilter('alice', {})).toBe(
      `this.spec.recipient_id == "alice" && this.spec.state == ${NotificationState.UNREAD}`,
    );
  });

  it('composes the caller severity and search criteria after the unread pin', () => {
    expect(
      markAllAsReadFilter('alice', {
        severity: [NotificationSeverity.CRITICAL],
        search: 'quota',
      }),
    ).toBe(
      `this.spec.recipient_id == "alice" && this.spec.state == ${NotificationState.UNREAD} && ` +
        `this.spec.severity in [${NotificationSeverity.CRITICAL}] && ` +
        `(this.spec.title.contains("quota") || this.spec.description.contains("quota"))`,
    );
  });

  it('ignores a whitespace-only search', () => {
    expect(markAllAsReadFilter('alice', { search: '   ' })).toBe(
      `this.spec.recipient_id == "alice" && this.spec.state == ${NotificationState.UNREAD}`,
    );
  });

  it('never carries a kind or announcement arm', () => {
    const filter = markAllAsReadFilter('alice', {});
    expect(filter).not.toContain('spec.kind');
  });
});

describe('severityInFilter', () => {
  it('matches any of the given severities', () => {
    expect(severityInFilter([NotificationSeverity.WARNING, NotificationSeverity.CRITICAL])).toBe(
      `this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('matches a single severity', () => {
    expect(severityInFilter([NotificationSeverity.INFO])).toBe(
      `this.spec.severity in [${NotificationSeverity.INFO}]`,
    );
  });
});

describe('subscriptionDeliveriesFilter', () => {
  it('matches deliveries by subscription id', () => {
    expect(subscriptionDeliveriesFilter('sub-123')).toBe('this.spec.subscription.id == "sub-123"');
  });

  it('escapes quotes and backslashes in the id literal', () => {
    expect(subscriptionDeliveriesFilter('a"b\\c')).toBe(
      'this.spec.subscription.id == "a\\"b\\\\c"',
    );
  });
});

describe('composeSubscriptionFilter', () => {
  it('composes a category filter that matches any object of the flow', () => {
    expect(
      composeSubscriptionFilter({ mode: 'category', category: 'computeInstance', severities: [] }),
    ).toBe('this.spec.object.compute_instance.id != ""');
  });

  it('maps each flow to its object arm', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'category',
        category: 'bareMetalInstance',
        severities: [],
      }),
    ).toBe('this.spec.object.bare_metal_instance.id != ""');
    expect(
      composeSubscriptionFilter({ mode: 'category', category: 'cluster', severities: [] }),
    ).toBe('this.spec.object.cluster.id != ""');
  });

  it('ands the severity clause onto the category clause', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'category',
        category: 'cluster',
        severities: [NotificationSeverity.WARNING, NotificationSeverity.CRITICAL],
      }),
    ).toBe(
      `this.spec.object.cluster.id != "" && this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('composes a resource filter that matches one object id', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'resource',
        resourceType: 'cluster',
        resourceId: 'prod-42',
        severities: [],
      }),
    ).toBe('this.spec.object.cluster.id == "prod-42"');
  });

  it('ands the severity clause onto the resource clause', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'resource',
        resourceType: 'computeInstance',
        resourceId: 'vm-1',
        severities: [NotificationSeverity.CRITICAL],
      }),
    ).toBe(
      `this.spec.object.compute_instance.id == "vm-1" && this.spec.severity in [${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('escapes quotes in the resource id literal', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'resource',
        resourceType: 'cluster',
        resourceId: 'a"b\\c',
        severities: [],
      }),
    ).toBe('this.spec.object.cluster.id == "a\\"b\\\\c"');
  });

  it('returns the custom expression verbatim', () => {
    expect(
      composeSubscriptionFilter({
        mode: 'custom',
        expression: 'this.spec.title.contains("quota")',
      }),
    ).toBe('this.spec.title.contains("quota")');
  });
});

describe('masterAnnouncementsFilter', () => {
  it('matches masters of the given scope only, never copies', async () => {
    const fixtures: MockApiFixtures = {
      notifications: [
        makeMasterAnnouncement('platform-master', NotificationScope.PLATFORM, 'shared'),
        makeMasterAnnouncement('tenant-master', NotificationScope.TENANT, 'tenant1'),
        makeNotification('own-copy', NotificationKind.ANNOUNCEMENT),
      ],
      // The caller must be the platform admin who manages the master rows.
      notificationsCaller: { username: 'alice', isPlatformAdmin: true },
    };
    const { result } = renderWithTransport(
      () =>
        useListResource(Notifications, {
          filter: masterAnnouncementsFilter(NotificationScope.PLATFORM),
        }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items.map((notification) => notification.id)).toEqual([
      'platform-master',
    ]);
    expect(result.current.data?.total).toBe(1);
  });

  it('pins tenant masters when asked', async () => {
    const { result } = renderWithTransport(
      () =>
        useListResource(Notifications, {
          filter: masterAnnouncementsFilter(NotificationScope.TENANT),
        }),
      {
        notifications: [
          makeMasterAnnouncement('platform-master', NotificationScope.PLATFORM, 'shared'),
          makeMasterAnnouncement('tenant-master', NotificationScope.TENANT, 'tenant1'),
        ],
        notificationsCaller: { username: 'boss', tenantAdminTenants: ['tenant1'] },
      },
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items.map((notification) => notification.id)).toEqual([
      'tenant-master',
    ]);
  });
});

describe('announcement constants', () => {
  it('names the announcement type the announcements tab sends', () => {
    expect(ANNOUNCEMENT_TYPE_BROADCAST).toBe('osac.notification.announcement.broadcast');
  });

  it('orders newest first', () => {
    expect(NEWEST_FIRST_ORDER).toBe('metadata.creation_timestamp desc');
  });
});

describe('notificationResourcePath', () => {
  const ref = (object: NotificationObjectReference['object']) =>
    create(NotificationObjectReferenceSchema, { object });

  it('returns /clusters/<id> for cluster refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'cluster', value: create(ClusterReferenceSchema, { id: 'cl-1' }) }),
      ),
    ).toBe('/clusters/cl-1');
  });

  it('returns /vms/<id> for compute instance refs', () => {
    expect(
      notificationResourcePath(
        ref({
          case: 'computeInstance',
          value: create(ComputeInstanceReferenceSchema, { id: 'vm-1' }),
        }),
      ),
    ).toBe('/vms/vm-1');
  });

  it('returns /bare-metal/<id> for bare metal instance refs', () => {
    expect(
      notificationResourcePath(
        ref({
          case: 'bareMetalInstance',
          value: create(BareMetalInstanceReferenceSchema, { id: 'bm-1' }),
        }),
      ),
    ).toBe('/bare-metal/bm-1');
  });

  it('returns /networking/subnets/<id> for subnet refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'subnet', value: create(SubnetReferenceSchema, { id: 'sn-1' }) }),
      ),
    ).toBe('/networking/subnets/sn-1');
  });

  it('returns /networking/virtual-networks/<id> for virtual network refs', () => {
    expect(
      notificationResourcePath(
        ref({
          case: 'virtualNetwork',
          value: create(VirtualNetworkReferenceSchema, { id: 'vn-1' }),
        }),
      ),
    ).toBe('/networking/virtual-networks/vn-1');
  });

  it('returns /networking/external-ips for external IP refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'externalIp', value: create(ExternalIPReferenceSchema, { id: 'eip-1' }) }),
      ),
    ).toBe('/networking/external-ips');
  });

  it('returns undefined when the reference is undefined', () => {
    expect(notificationResourcePath(undefined)).toBeUndefined();
  });

  it('returns undefined when the object oneof is unset', () => {
    expect(notificationResourcePath(create(NotificationObjectReferenceSchema, {}))).toBeUndefined();
  });
});

describe('mock transport fidelity', () => {
  it('fails loud when the caller fixture is missing', async () => {
    const transport = createMockConnectTransport({});
    const { wrapper } = makeWrapper(transport);
    const { result } = renderHook(() => useListResource(Notifications, {}), { wrapper });

    // The auth interceptor surfaces an unauthenticated call as UnauthorizedError.
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.error).toBeInstanceOf(UnauthorizedError);
  });

  it('scopes List per caller: own rows, masters only for managing admins', async () => {
    const fixtures: MockApiFixtures = {
      notifications: [
        makeNotification('own-row'),
        makeMasterAnnouncement('platform-master', NotificationScope.PLATFORM, 'shared'),
        makeMasterAnnouncement('tenant-master', NotificationScope.TENANT, 'tenant1'),
        makeMasterAnnouncement('other-tenant-master', NotificationScope.TENANT, 'tenant2'),
      ],
    };
    const list = (caller: NotificationsCaller) => {
      const transport = createMockConnectTransport({
        ...fixtures,
        notificationsCaller: caller,
      });
      const { wrapper } = makeWrapper(transport);
      return renderHook(() => useListResource(Notifications, {}), { wrapper });
    };

    const regularUser = list({ username: 'alice' });
    await waitFor(() => expect(regularUser.result.current.isSuccess).toBe(true));
    expect(regularUser.result.current.data?.items.map((notification) => notification.id)).toEqual([
      'own-row',
    ]);

    const platformAdmin = list({ username: 'admin', isPlatformAdmin: true });
    await waitFor(() => expect(platformAdmin.result.current.isSuccess).toBe(true));
    expect(platformAdmin.result.current.data?.items.map((notification) => notification.id)).toEqual(
      ['platform-master'],
    );

    const tenantAdmin = list({ username: 'boss', tenantAdminTenants: ['tenant1'] });
    await waitFor(() => expect(tenantAdmin.result.current.isSuccess).toBe(true));
    expect(tenantAdmin.result.current.data?.items.map((notification) => notification.id)).toEqual([
      'tenant-master',
    ]);
  });

  it('applies only the update mask to a stored notification', async () => {
    const notification = makeNotification('n-1', NotificationKind.QUOTA, NotificationState.UNREAD);
    const { result } = renderWithTransport(
      () => ({
        update: useUpdateResource(Notifications),
        get: useGetResource(Notifications, { id: 'n-1' }),
      }),
      { notifications: [notification] },
    );

    await act(async () => {
      await result.current.update.mutateAsync({
        object: { id: 'n-1', spec: { state: NotificationState.READ } },
      });
    });

    await waitFor(() =>
      expect(result.current.get.data?.object?.spec?.state).toBe(NotificationState.READ),
    );
    expect(result.current.get.data?.object?.spec?.title).toBe('n-1');
    expect(result.current.get.data?.object?.spec?.kind).toBe(NotificationKind.QUOTA);
    expect(result.current.get.data?.object?.spec?.severity).toBe(NotificationSeverity.INFO);
  });

  it('marks every matching unread row read in one bulk update and reports the count', async () => {
    const filter = notificationsListFilter({ state: [NotificationState.UNREAD] });
    const { result } = renderWithTransport(
      () => ({
        update: useUpdateResource(Notifications),
        unread: useListResource(Notifications, { filter }),
      }),
      {
        notifications: [
          makeNotification('unread-a', NotificationKind.EVENT, NotificationState.UNREAD),
          makeNotification('unread-b', NotificationKind.QUOTA, NotificationState.UNREAD),
          makeNotification('read-c', NotificationKind.EVENT, NotificationState.READ),
          makeMasterAnnouncement('master', NotificationScope.TENANT, 'tenant1'),
        ],
        notificationsCaller: { username: 'alice', tenantAdminTenants: ['tenant1'] },
      },
    );

    // The tenant-admin caller sees their own unread rows plus the unread master.
    await waitFor(() => expect(result.current.unread.data?.total).toBe(3));

    let response: { count: number } | undefined;
    await act(async () => {
      response = await result.current.update.mutateAsync({
        object: { spec: { state: NotificationState.READ } },
        updateMask: { paths: ['spec.state'] },
        filter,
      });
    });

    expect(response?.count).toBe(2);
    // The master announcement never matches a bulk update even though it is
    // unread and visible: only the single-object delete may touch it.
    await waitFor(() => expect(result.current.unread.data?.total).toBe(1));
    expect(result.current.unread.data?.items[0]?.id).toBe('master');
  });

  it('marks another recipient copy through the announcement arm when the filter does not pin the caller', async () => {
    // The server ORs its announcement visibility arm into every bulk update;
    // this pins the flip an unpinned (state-only) filter allows.
    const bobCopy = create(NotificationSchema, {
      id: 'bob-copy',
      metadata: { name: 'n-master-bob-tenant1', tenant: 'tenant1' },
      spec: {
        kind: NotificationKind.ANNOUNCEMENT,
        state: NotificationState.UNREAD,
        severity: NotificationSeverity.INFO,
        title: 'Planned maintenance',
        type: 'osac.notification.announcement.broadcast',
        scope: NotificationScope.TENANT,
        recipientId: 'bob',
      },
    });
    const filter = notificationsListFilter({ state: [NotificationState.UNREAD] });
    const { result } = renderWithTransport(
      () => ({
        update: useUpdateResource(Notifications),
        unread: useListResource(Notifications, { filter }),
      }),
      {
        notifications: [
          makeNotification('own-event', NotificationKind.EVENT, NotificationState.UNREAD),
          makeMasterAnnouncement('master', NotificationScope.TENANT, 'tenant1'),
          makeNotification('own-copy', NotificationKind.ANNOUNCEMENT, NotificationState.UNREAD),
          bobCopy,
        ],
        notificationsCaller: { username: 'alice', tenantAdminTenants: ['tenant1'] },
      },
    );

    // The List shows the caller's own unread rows plus the master; bob's copy
    // is outside the List scope but inside the bulk visibility arm.
    await waitFor(() => expect(result.current.unread.data?.total).toBe(3));

    let response: { count: number } | undefined;
    await act(async () => {
      response = await result.current.update.mutateAsync({
        object: { spec: { state: NotificationState.READ } },
        updateMask: { paths: ['spec.state'] },
        filter,
      });
    });

    // own-event, own-copy, and bob's copy flipped; the master never matches.
    expect(response?.count).toBe(3);
    await waitFor(() => expect(result.current.unread.data?.total).toBe(1));
    expect(result.current.unread.data?.items[0]?.id).toBe('master');
  });

  it('bulk deletes matching rows, never master announcements, and reports the count', async () => {
    const filter = notificationsListFilter({ state: [NotificationState.UNREAD] });
    const { result } = renderWithTransport(
      () => ({
        remove: useDeleteResource(Notifications),
        list: useListResource(Notifications, {}),
      }),
      {
        notifications: [
          makeNotification('row-a', NotificationKind.EVENT, NotificationState.READ),
          makeNotification('row-b', NotificationKind.EVENT, NotificationState.UNREAD),
          makeMasterAnnouncement('master', NotificationScope.TENANT, 'tenant1'),
        ],
        notificationsCaller: { username: 'alice', tenantAdminTenants: ['tenant1'] },
      },
    );
    await waitFor(() => expect(result.current.list.data?.total).toBe(3));

    let response: { count: number } | undefined;
    await act(async () => {
      response = await result.current.remove.mutateAsync({
        filter,
      });
    });

    // row-b is the only unread non-master row the caller can see; the master
    // never matches a bulk delete, and read rows are untouched.
    expect(response?.count).toBe(1);
    await waitFor(() => expect(result.current.list.data?.total).toBe(2));
    expect(result.current.list.data?.items.map((notification) => notification.id)).toEqual([
      'master',
      'row-a',
    ]);
  });

  it('fans out one unread copy per recipient when a master announcement is created', async () => {
    const users = [
      create(UserSchema, {
        id: 'alice',
        metadata: { name: 'alice', tenant: 'tenant1' },
        spec: { username: 'alice' },
      }),
      create(UserSchema, {
        id: 'bob',
        metadata: { name: 'bob', tenant: 'tenant1' },
        spec: { username: 'bob' },
      }),
    ];
    const { result } = renderWithTransport(
      () => ({
        create: useCreateResource(Notifications),
        list: useListResource(Notifications, {}),
      }),
      {
        users,
        notifications: [],
        // The caller is the tenant admin creating the announcement and one of
        // its recipients, so the copy lands in her own view.
        notificationsCaller: { username: 'alice', tenantAdminTenants: ['tenant1'] },
      },
    );

    let created: { object?: Notification } | undefined;
    await act(async () => {
      created = await result.current.create.mutateAsync({
        object: {
          metadata: { name: 'maintenance', tenant: 'tenant1' },
          spec: {
            kind: NotificationKind.ANNOUNCEMENT,
            severity: NotificationSeverity.INFO,
            title: 'Planned maintenance',
            type: 'osac.notification.announcement.broadcast',
            scope: NotificationScope.TENANT,
          },
        },
      });
    });

    const masterId = created?.object?.id;
    expect(masterId).toBeTruthy();
    await waitFor(() => expect(result.current.list.data?.total).toBe(2));
    const copy = result.current.list.data?.items.find(
      (notification) => notification.id !== masterId,
    );
    expect(copy?.spec?.recipientId).toBe('alice');
    expect(copy?.spec?.state).toBe(NotificationState.UNREAD);
    expect(copy?.spec?.title).toBe('Planned maintenance');
    expect(copy?.metadata?.tenant).toBe('tenant1');
    expect(copy?.metadata?.name).toBe(`n-${masterId}-alice-tenant1`);
  });

  it('deleting a master announcement deletes its copies', async () => {
    const users = [
      create(UserSchema, {
        id: 'alice',
        metadata: { name: 'alice', tenant: 'tenant1' },
        spec: { username: 'alice' },
      }),
    ];
    const { result } = renderWithTransport(
      () => ({
        create: useCreateResource(Notifications),
        remove: useDeleteResource(Notifications),
        list: useListResource(Notifications, {}),
      }),
      {
        users,
        notifications: [],
        notificationsCaller: { username: 'alice', tenantAdminTenants: ['tenant1'] },
      },
    );

    let created: { object?: Notification } | undefined;
    await act(async () => {
      created = await result.current.create.mutateAsync({
        object: {
          metadata: { name: 'maintenance', tenant: 'tenant1' },
          spec: {
            kind: NotificationKind.ANNOUNCEMENT,
            severity: NotificationSeverity.INFO,
            title: 'Planned maintenance',
            type: 'osac.notification.announcement.broadcast',
            scope: NotificationScope.TENANT,
          },
        },
      });
    });
    await waitFor(() => expect(result.current.list.data?.total).toBe(2));

    await act(async () => {
      await result.current.remove.mutateAsync({ id: created?.object?.id ?? '' });
    });

    // The master and its copy go together: nothing of the announcement is left.
    await waitFor(() => expect(result.current.list.data?.total).toBe(0));
  });

  it('does not reuse generated ids after a delete', async () => {
    const { result } = renderWithTransport(
      () => ({
        create: useCreateResource(Notifications),
        delete: useDeleteResource(Notifications),
      }),
      {
        notifications: [makeNotification('notification-1')],
        notificationsCaller: { username: 'boss', tenantAdminTenants: ['tenant1'] },
      },
    );

    let firstId: string | undefined;
    await act(async () => {
      const created = await result.current.create.mutateAsync({
        object: {
          metadata: { name: 'first' },
          spec: {
            kind: NotificationKind.ANNOUNCEMENT,
            severity: NotificationSeverity.INFO,
            title: 'first',
            type: 'osac.notification.announcement.broadcast',
            scope: NotificationScope.TENANT,
          },
        },
      });
      firstId = created.object?.id;
    });
    expect(firstId).toBeTruthy();

    await act(async () => {
      await result.current.delete.mutateAsync({ id: firstId ?? '' });
    });

    let secondId: string | undefined;
    await act(async () => {
      const created = await result.current.create.mutateAsync({
        object: {
          metadata: { name: 'second' },
          spec: {
            kind: NotificationKind.ANNOUNCEMENT,
            severity: NotificationSeverity.INFO,
            title: 'second',
            type: 'osac.notification.announcement.broadcast',
            scope: NotificationScope.TENANT,
          },
        },
      });
      secondId = created.object?.id;
    });

    expect(secondId).toBeTruthy();
    expect(secondId).not.toBe(firstId);
  });

  it('does not apply numeric matchers inside title search literals', async () => {
    const title = 'this.spec.kind == 1';
    const notification = create(NotificationSchema, {
      id: 'n-1',
      metadata: { name: 'n-1' },
      spec: {
        kind: NotificationKind.QUOTA,
        severity: NotificationSeverity.INFO,
        title,
        type: 'osac.notification.quota.warning',
        recipientId: 'alice',
      },
    });
    const filter = notificationsListFilter({ search: title });
    const { result } = renderWithTransport(() => useListResource(Notifications, { filter }), {
      notifications: [notification],
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.total).toBe(1);
  });

  it('rejects an unsupported order', async () => {
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { order: 'spec.severity asc' }),
      { notifications: [makeNotification('n-1')] },
    );

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.error).toBeTruthy();
  });

  it('orders by seconds, nanos, then id', async () => {
    const older = create(NotificationSchema, {
      id: 'b',
      metadata: { name: 'b', creationTimestamp: { seconds: 1n, nanos: 1 } },
      spec: {
        kind: NotificationKind.EVENT,
        severity: NotificationSeverity.INFO,
        title: 'older',
        type: 'osac.notification.event.test',
        recipientId: 'alice',
      },
    });
    const newer = create(NotificationSchema, {
      id: 'a',
      metadata: { name: 'a', creationTimestamp: { seconds: 1n, nanos: 2 } },
      spec: {
        kind: NotificationKind.EVENT,
        severity: NotificationSeverity.INFO,
        title: 'newer',
        type: 'osac.notification.event.test',
        recipientId: 'alice',
      },
    });
    const { result } = renderWithTransport(
      () =>
        useListResource(Notifications, {
          order: 'metadata.creation_timestamp desc',
          limit: 1,
        }),
      { notifications: [older, newer] },
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items[0]?.id).toBe('a');
  });

  it('rejects updates outside spec.state', async () => {
    const { result } = renderWithTransport(() => useUpdateResource(Notifications), {
      notifications: [makeNotification('n-1')],
    });

    await act(async () => {
      await expect(
        result.current.mutateAsync({
          object: { id: 'n-1', spec: { title: 'changed' } },
        }),
      ).rejects.toSatisfy(
        (error: unknown) => error instanceof ConnectError && error.code === Code.InvalidArgument,
      );
    });
  });
});
