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
  NotificationKind,
  type NotificationObjectReference,
  NotificationObjectReferenceSchema,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  Notifications,
  SubnetReferenceSchema,
  VirtualNetworkReferenceSchema,
} from '@osac/types';

import {
  INBOX_NOTIFICATION_KINDS,
  UNREAD_INBOX_FILTER,
  canDismiss,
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
  type MockTransportOverrides,
  createMockConnectTransport,
} from '../../test-utils/createMockConnectTransport';

const makeNotification = (
  id: string,
  kind: NotificationKind = NotificationKind.EVENT,
  state: NotificationState = NotificationState.UNREAD,
  recipientId = 'user-1',
  scope?: NotificationScope,
) =>
  create(NotificationSchema, {
    id,
    metadata: { name: id, creationTimestamp: { seconds: 1n, nanos: 0 } },
    spec: {
      kind,
      state,
      severity: NotificationSeverity.INFO,
      title: id,
      type: 'osac.notification.event.test',
      recipientId,
      scope,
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
  fixtures: Parameters<typeof createMockConnectTransport>[0] = {},
  overrides: MockTransportOverrides = {},
) => {
  const transport = createMockConnectTransport(fixtures, overrides);
  const { wrapper, queryClient } = makeWrapper(transport);
  return { ...renderHook(hook, { wrapper }), queryClient };
};

describe('notificationsListFilter', () => {
  it.each([
    ['no criteria', {}, undefined],
    [
      'kinds only',
      { kinds: [NotificationKind.ANNOUNCEMENT] },
      `this.spec.kind in [${NotificationKind.ANNOUNCEMENT}]`,
    ],
    [
      'kind list',
      { kinds: [NotificationKind.EVENT, NotificationKind.QUOTA] },
      `this.spec.kind in [${NotificationKind.EVENT}, ${NotificationKind.QUOTA}]`,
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
      'scope',
      { scope: NotificationScope.TENANT },
      `this.spec.scope == ${NotificationScope.TENANT}`,
    ],
    ['search contains', { search: 'quota' }, 'this.spec.title.contains("quota")'],
    ['search is trimmed', { search: '  quota  ' }, 'this.spec.title.contains("quota")'],
    ['whitespace-only search is ignored', { search: '   ' }, undefined],
    [
      'search escapes quotes and backslashes',
      { search: 'a"b\\c' },
      'this.spec.title.contains("a\\"b\\\\c")',
    ],
    [
      'all combined into a single && string',
      {
        kinds: [NotificationKind.EVENT],
        severity: [NotificationSeverity.CRITICAL],
        state: [NotificationState.UNREAD, NotificationState.READ],
        search: 'quota',
      },
      `this.spec.kind in [${NotificationKind.EVENT}] && this.spec.severity in [${NotificationSeverity.CRITICAL}] && this.spec.state in [${NotificationState.UNREAD}, ${NotificationState.READ}] && this.spec.title.contains("quota")`,
    ],
  ])('%s', (_name, criteria, expected) => {
    expect(notificationsListFilter(criteria)).toBe(expected);
  });
});

describe('UNREAD_INBOX_FILTER', () => {
  it('matches unread state and excludes master announcements', () => {
    expect(UNREAD_INBOX_FILTER).toBe(
      `(this.spec.kind != ${NotificationKind.ANNOUNCEMENT} || this.spec.recipient_id != "") && this.spec.state == ${NotificationState.UNREAD}`,
    );
  });

  it('counts unread rows of every kind, including announcement copies', async () => {
    const fixtures = {
      notifications: [
        makeNotification('unread-event', NotificationKind.EVENT, NotificationState.UNREAD),
        makeNotification('unread-quota', NotificationKind.QUOTA, NotificationState.UNREAD),
        makeNotification('unread-meter', NotificationKind.METER, NotificationState.UNREAD),
        makeNotification('unread-billing', NotificationKind.BILLING, NotificationState.UNREAD),
        makeNotification(
          'unread-unspecified',
          NotificationKind.UNSPECIFIED,
          NotificationState.UNREAD,
        ),
        makeNotification(
          'unread-announcement-copy',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.UNREAD,
        ),
        // A master announcement is a management record, not the caller's row.
        makeNotification(
          'unread-announcement-master',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.UNREAD,
          '',
        ),
        makeNotification('read-event', NotificationKind.EVENT, NotificationState.READ),
      ],
    };
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { filter: UNREAD_INBOX_FILTER, limit: 1 }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.total).toBe(6);
  });

  it('keeps the inbox kind constants for dismiss rules only', () => {
    expect(INBOX_NOTIFICATION_KINDS).toEqual([
      NotificationKind.EVENT,
      NotificationKind.QUOTA,
      NotificationKind.METER,
      NotificationKind.BILLING,
    ]);
    expect(INBOX_NOTIFICATION_KINDS).not.toContain(NotificationKind.ANNOUNCEMENT);
  });
});

describe('canDismiss', () => {
  it('lets any reader dismiss the inbox kinds', () => {
    for (const kind of INBOX_NOTIFICATION_KINDS) {
      expect(canDismiss(makeNotification('n-1', kind), 'tenant-user')).toBe(true);
    }
  });

  it('lets the owner dismiss their own announcement copy whatever the scope', () => {
    // A copy is a personal row, so scope rules apply to masters only: a
    // tenant user dismisses even a platform-scope copy of their own.
    const platformCopy = makeNotification(
      'n-1',
      NotificationKind.ANNOUNCEMENT,
      NotificationState.UNREAD,
      'user-1',
      NotificationScope.PLATFORM,
    );
    expect(canDismiss(platformCopy, 'tenant-user')).toBe(true);
    expect(canDismiss(platformCopy, 'admin')).toBe(true);

    const tenantCopy = makeNotification(
      'n-2',
      NotificationKind.ANNOUNCEMENT,
      NotificationState.UNREAD,
      'user-1',
      NotificationScope.TENANT,
    );
    expect(canDismiss(tenantCopy, 'tenant-user')).toBe(true);
  });

  it('keeps masters on the scope role rules', () => {
    const platformMaster = makeNotification(
      'n-1',
      NotificationKind.ANNOUNCEMENT,
      NotificationState.UNREAD,
      '',
      NotificationScope.PLATFORM,
    );
    expect(canDismiss(platformMaster, 'admin')).toBe(true);
    expect(canDismiss(platformMaster, 'tenant-admin')).toBe(false);
    expect(canDismiss(platformMaster, 'tenant-user')).toBe(false);

    const tenantMaster = makeNotification(
      'n-2',
      NotificationKind.ANNOUNCEMENT,
      NotificationState.UNREAD,
      '',
      NotificationScope.TENANT,
    );
    expect(canDismiss(tenantMaster, 'tenant-admin')).toBe(true);
    expect(canDismiss(tenantMaster, 'admin')).toBe(false);
    expect(canDismiss(tenantMaster, 'tenant-user')).toBe(false);
  });
});

describe('myRowsListFilter', () => {
  it('excludes master announcements even with no other criteria', () => {
    expect(myRowsListFilter({})).toBe(
      `(this.spec.kind != ${NotificationKind.ANNOUNCEMENT} || this.spec.recipient_id != "")`,
    );
  });

  it('ands the criteria onto the exclusion clause', () => {
    expect(myRowsListFilter({ state: [NotificationState.READ] })).toBe(
      `(this.spec.kind != ${NotificationKind.ANNOUNCEMENT} || this.spec.recipient_id != "") && this.spec.state in [${NotificationState.READ}]`,
    );
  });

  it('lists announcement copies but not masters through the transport', async () => {
    const fixtures = {
      notifications: [
        makeNotification('event-row', NotificationKind.EVENT, NotificationState.UNREAD),
        makeNotification(
          'announcement-copy',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.READ,
        ),
        makeNotification(
          'announcement-master',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.READ,
          '',
        ),
      ],
    };
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { filter: myRowsListFilter({}) }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items.map((item) => item.id)).toEqual([
      'event-row',
      'announcement-copy',
    ]);
  });
});

describe('masterAnnouncementsFilter', () => {
  it('matches master announcements of any scope', () => {
    expect(masterAnnouncementsFilter()).toBe(
      `this.spec.kind == ${NotificationKind.ANNOUNCEMENT} && this.spec.recipient_id == ""`,
    );
  });

  it('pins the scope when given', () => {
    expect(masterAnnouncementsFilter(NotificationScope.TENANT)).toBe(
      `this.spec.kind == ${NotificationKind.ANNOUNCEMENT} && this.spec.recipient_id == "" && this.spec.scope == ${NotificationScope.TENANT}`,
    );
  });

  it('lists masters but never per-user copies through the transport', async () => {
    const fixtures = {
      notifications: [
        makeNotification(
          'announcement-master',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.UNREAD,
          '',
        ),
        makeNotification(
          'announcement-copy',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.READ,
        ),
        makeNotification('event-row', NotificationKind.EVENT, NotificationState.UNREAD),
      ],
    };
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { filter: masterAnnouncementsFilter() }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.items.map((item) => item.id)).toEqual(['announcement-master']);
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

  it('builds the route from the contract-guaranteed reference id', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'cluster', value: create(ClusterReferenceSchema, { id: 'cluster-1' }) }),
      ),
    ).toBe('/clusters/cluster-1');
  });
});

describe('mock transport fidelity', () => {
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

  it('does not reuse generated ids after a delete', async () => {
    const { result } = renderWithTransport(
      () => ({
        create: useCreateResource(Notifications),
        delete: useDeleteResource(Notifications),
      }),
      { notifications: [makeNotification('notification-1')] },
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
