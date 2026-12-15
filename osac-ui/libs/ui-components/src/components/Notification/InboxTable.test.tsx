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
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import InboxTable from './InboxTable';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useListResource: vi.fn(),
  useListAllResources: vi.fn(),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

const NOW_SECONDS = BigInt(Math.floor(Date.now() / 1000));

const unreadEvent = create(NotificationSchema, {
  id: 'notif-event-1',
  metadata: {
    name: 'notif-event-1',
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

const readEvent = create(NotificationSchema, {
  id: 'notif-event-2',
  metadata: {
    name: 'notif-event-2',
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

const ALL_ITEMS = [unreadEvent, readEvent, tenantAnnouncement];

const markAllRefetch = vi.fn().mockResolvedValue({ data: { items: [unreadEvent] } });

const mockList = (items: typeof ALL_ITEMS, { unreadTotal = 0 }: { unreadTotal?: number } = {}) => {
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
    refetch: markAllRefetch,
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
};

const renderTable = (routerEntries?: string[]) =>
  render(
    <TestProviders routerEntries={routerEntries}>
      <InboxTable />
    </TestProviders>,
  );

describe('InboxTable', () => {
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

  beforeEach(() => {
    vi.resetAllMocks();
    updateResource.mutateAsync.mockResolvedValue({});
    deleteResource.mutateAsync.mockResolvedValue({});
    markAllRefetch.mockClear();
    markAllRefetch.mockResolvedValue({ data: { items: [unreadEvent] } });
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateResource as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteResource as never);
  });

  it('renders rows from fixtures with severity and source', () => {
    mockList(ALL_ITEMS);
    renderTable();

    expect(screen.getByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.getByText('Instance ready')).toBeInTheDocument();
    expect(screen.getByText('Planned maintenance')).toBeInTheDocument();
    expect(screen.getByText('osac-quota')).toBeInTheDocument();
    expect(screen.getAllByText('Announcement').length).toBeGreaterThan(0);
    expect(screen.getByText('Critical')).toBeInTheDocument();
    expect(screen.getByText('Info')).toBeInTheDocument();
    expect(screen.getByText('Warning')).toBeInTheDocument();
  });

  it('opens the detail modal from the title button', async () => {
    const user = userEvent.setup();
    mockList([tenantAnnouncement]);
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Planned maintenance' }));

    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(screen.getByText('Saturday maintenance window.')).toBeInTheDocument();
  });

  it('marks as read with the spec.state update mask', async () => {
    const user = userEvent.setup();
    mockList([unreadEvent]);
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Actions for Quota hard limit reached' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    expect(updateResource.mutateAsync).toHaveBeenCalledWith({
      object: { id: 'notif-event-1', spec: { state: NotificationState.READ } },
      updateMask: { paths: ['spec.state'] },
    });
  });

  it('marks all unread as read after confirmation', async () => {
    const user = userEvent.setup();
    mockList([unreadEvent], { unreadTotal: 1 });
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Mark all as read' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('Mark all 1 unread notification as read?')).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    expect(markAllRefetch).toHaveBeenCalled();
    expect(updateResource.mutateAsync).toHaveBeenCalledWith({
      object: { id: 'notif-event-1', spec: { state: NotificationState.READ } },
      updateMask: { paths: ['spec.state'] },
    });
    expect(await screen.findByText('Marked 1 notification as read')).toBeInTheDocument();
  });

  it('shows the empty state when there are no notifications', () => {
    mockList([], { total: 0 });
    renderTable();

    expect(screen.getByText('No notifications yet')).toBeInTheDocument();
  });

  it('shows a clear-filters action when filtered to zero results', () => {
    mockList([], { total: 0 });
    renderTable(['/?severity=critical']);

    expect(screen.getByText('No notifications match your filters')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear filters' })).toBeInTheDocument();
  });
});
