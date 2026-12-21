import { create } from '@bufbuild/protobuf';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import {
  type Notification,
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationsUpdateRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import InboxTable from './InboxTable';

const NOW_SECONDS = BigInt(Math.floor(Date.now() / 1000));

const makeNotification = (
  id: string,
  kind: NotificationKind,
  state: NotificationState,
  severity: NotificationSeverity,
  title: string,
  secondsAgo = 0n,
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: {
      name: id,
      tenant: 'tenant1',
      creationTimestamp: { seconds: NOW_SECONDS - secondsAgo, nanos: 0 },
    },
    spec: {
      kind,
      severity,
      type: `osac.notification.${NotificationKind[kind].toLowerCase()}.test`,
      source: kind === NotificationKind.ANNOUNCEMENT ? '' : 'osac-test',
      recipientId: kind === NotificationKind.ANNOUNCEMENT ? '' : 'user-1',
      scope:
        kind === NotificationKind.ANNOUNCEMENT
          ? NotificationScope.TENANT
          : NotificationScope.UNSPECIFIED,
      title,
      description: `${title} description`,
      state,
      details: {},
    },
  });

const unreadEvent = makeNotification(
  'notif-event-1',
  NotificationKind.EVENT,
  NotificationState.UNREAD,
  NotificationSeverity.CRITICAL,
  'Quota hard limit reached',
);
const unreadQuota = makeNotification(
  'notif-quota-1',
  NotificationKind.QUOTA,
  NotificationState.UNREAD,
  NotificationSeverity.WARNING,
  'Quota warning',
  60n,
);
const unreadMeter = makeNotification(
  'notif-meter-1',
  NotificationKind.METER,
  NotificationState.UNREAD,
  NotificationSeverity.INFO,
  'Meter threshold',
  120n,
);
const unreadBilling = makeNotification(
  'notif-billing-1',
  NotificationKind.BILLING,
  NotificationState.UNREAD,
  NotificationSeverity.INFO,
  'Billing balance low',
  180n,
);
const readEvent = makeNotification(
  'notif-event-2',
  NotificationKind.EVENT,
  NotificationState.READ,
  NotificationSeverity.INFO,
  'Instance ready',
  3600n,
);
const renderTable = (
  notifications: Notification[],
  routerEntries?: string[],
  onUpdate?: (request: NotificationsUpdateRequest) => void,
) =>
  render(
    <TestProviders
      apiFixtures={{ notifications }}
      transportOverrides={{
        onNotificationUpdate: (request) => {
          onUpdate?.(request);
          return { object: request.object };
        },
      }}
      routerEntries={routerEntries}
    >
      <InboxTable />
    </TestProviders>,
  );

describe('InboxTable', () => {
<<<<<<< HEAD
  it('applies the inbox kind filter and renders only inbox items', async () => {
    let capturedFilter: string | undefined;
    render(
      <TestProviders
        apiFixtures={{ notifications: [] }}
        transportOverrides={{
          onNotificationList: (request) => {
            capturedFilter = request.filter;
            return {
              items: [unreadEvent, unreadQuota, unreadMeter, unreadBilling],
              size: 4,
              total: 4,
            };
          },
        }}
        routerEntries={['/notifications']}
      >
        <InboxTable />
      </TestProviders>,
    );
||||||| parent of 7aafc24b5 (Keep announcements out of the inbox state filters)
  it('renders every inbox kind and announcements', async () => {
    renderTable([unreadEvent, unreadQuota, unreadMeter, unreadBilling, tenantAnnouncement]);
=======
  it('renders every inbox kind and excludes announcements', async () => {
    renderTable([unreadEvent, unreadQuota, unreadMeter, unreadBilling, tenantAnnouncement]);
>>>>>>> 7aafc24b5 (Keep announcements out of the inbox state filters)

    expect(await screen.findByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.getByText('Quota warning')).toBeInTheDocument();
    expect(screen.getByText('Meter threshold')).toBeInTheDocument();
    expect(screen.getByText('Billing balance low')).toBeInTheDocument();
<<<<<<< HEAD
    expect(screen.queryByText('Planned maintenance')).not.toBeInTheDocument();
    expect(capturedFilter).toContain('this.spec.kind in [');
||||||| parent of 7aafc24b5 (Keep announcements out of the inbox state filters)
    expect(screen.getByText('Planned maintenance')).toBeInTheDocument();
=======
    expect(screen.queryByText('Planned maintenance')).not.toBeInTheDocument();
>>>>>>> 7aafc24b5 (Keep announcements out of the inbox state filters)
  });

  it('marks a quota notification as read with a state-only mask', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadQuota], undefined, (request) => updates.push(request));

    await user.click(await screen.findByRole('button', { name: 'Actions for Quota warning' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-quota-1');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
  });

  it('marks all unread notifications in the active filter as read', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadEvent, unreadQuota, readEvent], ['/?severity=critical'], (request) =>
      updates.push(request),
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 1 matching unread notification as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-event-1');
  });

  it('marks all unread inbox rows when the state filter is read', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable(
      [unreadEvent, unreadQuota, readEvent],
      ['/?state=read'],
      (request) => updates.push(request),
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('Mark all 2 unread notifications as read?')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(2));
    expect(updates.map((request) => request.object?.id).sort()).toEqual([
      'notif-event-1',
      'notif-quota-1',
    ]);
  });

  it('uses server pagination', async () => {
    const user = userEvent.setup();
    const notifications = Array.from({ length: 11 }, (_, index) =>
      makeNotification(
        `notif-${index}`,
        NotificationKind.EVENT,
        NotificationState.READ,
        NotificationSeverity.INFO,
        `Notification ${index + 1}`,
        BigInt(index),
      ),
    );
    renderTable(notifications);

    expect(await screen.findByText('Notification 1')).toBeInTheDocument();
    expect(screen.queryByText('Notification 11')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Go to next page' }));

    expect(await screen.findByText('Notification 11')).toBeInTheDocument();
    expect(screen.queryByText('Notification 1')).not.toBeInTheDocument();
  });

  it('shows the empty state when there are no notifications', async () => {
    renderTable([]);

    expect(await screen.findByText('No notifications yet')).toBeInTheDocument();
  });

  it('shows a clear-filters action when filtered to zero results', async () => {
    renderTable([], ['/?severity=critical']);

    expect(await screen.findByText('No notifications match your filters')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear filters' })).toBeInTheDocument();
  });
});
