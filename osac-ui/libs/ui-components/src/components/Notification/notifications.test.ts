import React, { type ReactNode, createElement } from 'react';
import { create } from '@bufbuild/protobuf';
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
  type NotificationsDeleteRequest,
  type NotificationsListRequest,
  type NotificationsUpdateRequest,
  SubnetReferenceSchema,
  VirtualNetworkReferenceSchema,
} from '@osac/types';

import {
  ANNOUNCEMENT_LIST_FILTER,
  INBOX_NOTIFICATION_KINDS,
  NEWEST_FIRST_ORDER,
  UNREAD_INBOX_FILTER,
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
  it('matches exactly the four inbox kinds and unread state', () => {
    expect(UNREAD_INBOX_FILTER).toBe(
      `this.spec.kind in [${NotificationKind.EVENT}, ${NotificationKind.QUOTA}, ${NotificationKind.METER}, ${NotificationKind.BILLING}] && this.spec.state == ${NotificationState.UNREAD}`,
    );
  });

  it('excludes UNSPECIFIED and ANNOUNCEMENT from the unread inbox count', async () => {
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
          'unread-announcement',
          NotificationKind.ANNOUNCEMENT,
          NotificationState.UNREAD,
        ),
        makeNotification('read-event', NotificationKind.EVENT, NotificationState.READ),
      ],
    };
    const { result } = renderWithTransport(
      () => useListResource(Notifications, { filter: UNREAD_INBOX_FILTER, limit: 1 }),
      fixtures,
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.total).toBe(4);
  });

  it('covers every inbox kind and excludes announcements', () => {
    expect(INBOX_NOTIFICATION_KINDS).toEqual([
      NotificationKind.EVENT,
      NotificationKind.QUOTA,
      NotificationKind.METER,
      NotificationKind.BILLING,
    ]);
    expect(INBOX_NOTIFICATION_KINDS).not.toContain(NotificationKind.ANNOUNCEMENT);
  });
});

describe('ANNOUNCEMENT_LIST_FILTER', () => {
  it('matches announcements exactly', () => {
    expect(ANNOUNCEMENT_LIST_FILTER).toBe(`this.spec.kind == ${NotificationKind.ANNOUNCEMENT}`);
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

  it('returns undefined when the ref id is missing', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'cluster', value: create(ClusterReferenceSchema, { id: '' }) }),
      ),
    ).toBeUndefined();
  });
});

describe('notification resource hooks', () => {
  it('lists notifications with newest-first server ordering', async () => {
    let request: NotificationsListRequest | undefined;
    const { result } = renderWithTransport(
      () =>
        useListResource(Notifications, {
          order: NEWEST_FIRST_ORDER,
          filter: 'this.spec.state == 1',
          limit: 5,
        }),
      {},
      {
        onNotificationList: (req) => {
          request = req;
          return { items: [], size: 0, total: 0 };
        },
      },
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(request?.order).toBe(NEWEST_FIRST_ORDER);
    expect(request?.filter).toBe('this.spec.state == 1');
    expect(request?.limit).toBe(5);
  });

  it('gets one notification by id', async () => {
    const notification = makeNotification('n-1');
    const { result } = renderWithTransport(() => useGetResource(Notifications, { id: 'n-1' }), {
      notifications: [notification],
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.object?.id).toBe('n-1');
  });

  it('creates a notification', async () => {
    const { result } = renderWithTransport(() => useCreateResource(Notifications));

    await act(async () => {
      const response = await result.current.mutateAsync({
        object: makeNotification('n-new'),
      });
      expect(response.object?.id).toBe('n-new');
    });
  });

  it('derives the update mask from a state-only object', async () => {
    let request: NotificationsUpdateRequest | undefined;
    const { result } = renderWithTransport(
      () => useUpdateResource(Notifications),
      {},
      {
        onNotificationUpdate: (req) => {
          request = req;
          return { object: req.object };
        },
      },
    );

    await act(async () => {
      await result.current.mutateAsync({
        object: { id: 'n-1', spec: { state: NotificationState.READ } },
      });
    });

    expect(request?.object?.id).toBe('n-1');
    expect(request?.object?.spec?.state).toBe(NotificationState.READ);
    expect(request?.updateMask?.paths).toEqual(['spec.state']);
  });

  it('deletes a notification by id', async () => {
    let request: NotificationsDeleteRequest | undefined;
    const { result } = renderWithTransport(
      () => useDeleteResource(Notifications),
      {
        notifications: [makeNotification('n-1')],
      },
      {
        onNotificationDelete: (req) => {
          request = req;
          return {};
        },
      },
    );

    await act(async () => {
      await result.current.mutateAsync({ id: 'n-1' });
    });

    expect(request?.id).toBe('n-1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
  });
});
