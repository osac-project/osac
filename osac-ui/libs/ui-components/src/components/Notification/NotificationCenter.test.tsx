import { create } from '@bufbuild/protobuf';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
} from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationBell from './NotificationBell';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useListResource: vi.fn(),
  useListAllResources: vi.fn(),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

const NOW_SECONDS = BigInt(Math.floor(Date.now() / 1000));

const criticalUnread = create(NotificationSchema, {
  id: 'notif-critical-1',
  metadata: {
    name: 'notif-critical-1',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.EVENT,
    severity: NotificationSeverity.CRITICAL,
    type: 'osac.notification.quota.hard_limit',
    source: 'osac-quota',
    recipientId: 'user-1',
    scope: NotificationScope.UNSPECIFIED,
    title: 'Quota hard limit reached',
    description: 'Cluster quota exceeded.',
    state: NotificationState.UNREAD,
    details: {},
  },
});

const infoRead = create(NotificationSchema, {
  id: 'notif-info-1',
  metadata: {
    name: 'notif-info-1',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS - 3600n, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.EVENT,
    severity: NotificationSeverity.INFO,
    type: 'osac.notification.instance.ready',
    source: 'osac-fulfillment',
    recipientId: 'user-1',
    scope: NotificationScope.UNSPECIFIED,
    title: 'Instance ready',
    description: 'Your instance booted.',
    state: NotificationState.READ,
    details: {},
  },
});

const tenantAnnouncement = create(NotificationSchema, {
  id: 'notif-announcement-1',
  metadata: {
    name: 'notif-announcement-1',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS - 7200n, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.ANNOUNCEMENT,
    severity: NotificationSeverity.WARNING,
    type: 'osac.notification.announcement.broadcast',
    source: '',
    recipientId: '',
    scope: NotificationScope.TENANT,
    title: 'Planned maintenance',
    description: 'Saturday maintenance window.',
    state: NotificationState.UNSPECIFIED,
    details: {},
  },
});

const clearAllRefetch = vi.fn();

const mockLists = (items: unknown[], unreadTotal: number) => {
  vi.mocked(resourceApi.useListResource).mockImplementation(((
    _service: unknown,
    request?: { limit?: number },
  ) => {
    if (request?.limit === 1) {
      return {
        data: { items: [], size: 0, total: unreadTotal },
        isLoading: false,
        isPlaceholderData: false,
        error: undefined,
      };
    }
    return {
      data: { items: [], size: 0, total: 0 },
      isLoading: false,
      isPlaceholderData: false,
      error: undefined,
    };
  }) as never);
  vi.mocked(resourceApi.useListAllResources).mockReturnValue({
    data: { items, size: items.length, total: items.length },
    refetch: clearAllRefetch,
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
};

const renderBell = (role?: UserRole) =>
  render(
    <TestProviders session={role ? { role } : undefined}>
      <NotificationBell />
    </TestProviders>,
  );

describe('NotificationBell', () => {
  const updateResource = {
    mutateAsync: vi.fn().mockResolvedValue({}),
    isPending: false,
    error: null,
    reset: vi.fn(),
  };
  const deleteResource = {
    mutate: vi.fn(),
    mutateAsync: vi.fn().mockResolvedValue({}),
    isPending: false,
    error: null,
    reset: vi.fn(),
  };
  const listAll = {
    data: undefined,
    refetch: clearAllRefetch,
    isLoading: false,
  };

  beforeEach(() => {
    vi.resetAllMocks();
    updateResource.mutateAsync.mockResolvedValue({});
    deleteResource.mutateAsync.mockResolvedValue({});
    listAll.refetch.mockResolvedValue({ data: { items: [] } });
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateResource as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteResource as never);
    vi.mocked(resourceApi.useListAllResources).mockReturnValue(listAll as never);
  });

  it('shows no badge when there are no unread notifications', () => {
    mockLists([], 0);
    renderBell();

    expect(screen.getByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.queryByText('99+')).not.toBeInTheDocument();
  });

  it('shows the unread count in the badge', () => {
    mockLists([], 7);
    renderBell();

    expect(screen.getByRole('button', { name: 'Notifications, 7 unread' })).toBeInTheDocument();
    expect(screen.getByText('7')).toBeInTheDocument();
  });

  it('caps the badge at 99+', () => {
    mockLists([], 150);
    renderBell();

    expect(screen.getByText('99+')).toBeInTheDocument();
  });

  it('lists critical and other alerts when opened', async () => {
    const user = userEvent.setup();
    mockLists([criticalUnread, infoRead], 1);
    renderBell();

    await user.click(screen.getByRole('button', { name: 'Notifications, 1 unread' }));

    expect(await screen.findByRole('dialog', { name: 'Notifications' })).toBeInTheDocument();
    const critical = screen.getByRole('region', { name: 'Critical' });
    expect(within(critical).getByText('Quota hard limit reached')).toBeInTheDocument();
    const other = screen.getByRole('region', { name: 'Other alerts' });
    expect(within(other).getByText('Instance ready')).toBeInTheDocument();
    expect(screen.getByText('1 unread')).toBeInTheDocument();
  });

  it('marks an unread item as read and opens the detail modal on item click', async () => {
    const user = userEvent.setup();
    mockLists([criticalUnread], 1);
    renderBell();

    await user.click(screen.getByRole('button', { name: 'Notifications, 1 unread' }));
    await user.click(await screen.findByRole('button', { name: 'Quota hard limit reached' }));

    expect(updateResource.mutateAsync).toHaveBeenCalledWith({
      object: { id: 'notif-critical-1', spec: { state: NotificationState.READ } },
      updateMask: { paths: ['spec.state'] },
    });
    expect(
      await screen.findByRole('dialog', { name: /Quota hard limit reached/ }),
    ).toBeInTheDocument();
  });

  it('closes the panel on Escape', async () => {
    const user = userEvent.setup();
    mockLists([criticalUnread], 1);
    renderBell();

    await user.click(screen.getByRole('button', { name: 'Notifications, 1 unread' }));
    expect(await screen.findByRole('dialog', { name: 'Notifications' })).toBeInTheDocument();

    await user.keyboard('{Escape}');
    expect(screen.queryByRole('dialog', { name: 'Notifications' })).not.toBeInTheDocument();
  });

  it('clears all manageable notifications and keeps announcements the caller cannot dismiss', async () => {
    const user = userEvent.setup();
    listAll.refetch.mockResolvedValue({
      data: { items: [criticalUnread, infoRead, tenantAnnouncement] },
    });
    mockLists([criticalUnread, infoRead, tenantAnnouncement], 1);
    renderBell('tenant-user');

    await user.click(screen.getByRole('button', { name: 'Notifications, 1 unread' }));
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Clear all' }));

    const dialog = await screen.findByRole('dialog', { name: /Clear all?/ });
    await user.click(within(dialog).getByRole('button', { name: 'Clear all' }));

    expect(listAll.refetch).toHaveBeenCalled();
    expect(deleteResource.mutateAsync).toHaveBeenCalledTimes(2);
    expect(deleteResource.mutateAsync).toHaveBeenCalledWith({ id: 'notif-critical-1' });
    expect(deleteResource.mutateAsync).toHaveBeenCalledWith({ id: 'notif-info-1' });
    expect(deleteResource.mutateAsync).not.toHaveBeenCalledWith({
      id: 'notif-announcement-1',
    });
    expect(await screen.findByText('Dismissed 2 notifications')).toBeInTheDocument();
  });
});
