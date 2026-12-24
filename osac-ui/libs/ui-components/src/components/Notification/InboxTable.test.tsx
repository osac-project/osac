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
  recipientId = 'user-1',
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
      // Announcement rows in the inbox are per-user copies addressed to the
      // signed-in user, exactly like any other inbox row; masters stay out.
      recipientId,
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
const readEvent = makeNotification(
  'notif-event-2',
  NotificationKind.EVENT,
  NotificationState.READ,
  NotificationSeverity.INFO,
  'Instance ready',
  3600n,
);
const unreadAnnouncementCopy = makeNotification(
  'notif-announcement-1',
  NotificationKind.ANNOUNCEMENT,
  NotificationState.UNREAD,
  NotificationSeverity.INFO,
  'Planned maintenance',
  30n,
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
  it('sends no kinds restriction and renders announcement copies', async () => {
    const filters = new Set<string>();
    render(
      <TestProviders
        apiFixtures={{ notifications: [] }}
        transportOverrides={{
          onNotificationList: (request) => {
            filters.add(request.filter ?? '');
            return {
              items: [unreadEvent, unreadAnnouncementCopy],
              size: 2,
              total: 2,
            };
          },
        }}
        routerEntries={['/notifications']}
      >
        <InboxTable />
      </TestProviders>,
    );

    expect(await screen.findByText('Quota hard limit reached')).toBeInTheDocument();
    // Announcement copies are normal inbox rows and render the pill.
    expect(screen.getByText('Planned maintenance')).toBeInTheDocument();
    expect(screen.getByText('Announcement')).toBeInTheDocument();
    // Both queries carry the master-announcement exclusion; the unread count
    // used by mark-all adds the unread pin on top.
    const exclusion = `(this.spec.kind != ${NotificationKind.ANNOUNCEMENT} || this.spec.recipient_id != "")`;
    expect(filters).toEqual(
      new Set([exclusion, `${exclusion} && this.spec.state == ${NotificationState.UNREAD}`]),
    );
  });

  it('excludes master announcements from the list', async () => {
    renderTable([
      unreadEvent,
      makeNotification(
        'notif-announcement-master',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNREAD,
        NotificationSeverity.INFO,
        'Planned maintenance',
        30n,
        '',
      ),
    ]);

    expect(await screen.findByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.queryByText('Planned maintenance')).not.toBeInTheDocument();
  });

  it('marks an announcement copy as read like any other row', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadAnnouncementCopy], undefined, (request) => updates.push(request));

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Planned maintenance' }),
    );
    // The copy is the signed-in user's own row, so dismiss is offered too.
    expect(await screen.findByRole('menuitem', { name: 'Dismiss' })).toBeInTheDocument();
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-announcement-1');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
  });

  it('confirms dismiss with a normal primary button, not danger', async () => {
    const user = userEvent.setup();
    renderTable([unreadEvent]);

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Dismiss' });
    expect(confirm).toHaveClass('pf-m-primary');
    expect(confirm).not.toHaveClass('pf-m-danger');
  });

  it('renders titles through Truncate, bold for unread rows only', async () => {
    renderTable([unreadEvent, readEvent]);

    await screen.findByText('Quota hard limit reached');
    const unreadTruncate = screen
      .getByText('Quota hard limit reached')
      .closest('.pf-v6-c-truncate');
    expect(unreadTruncate).not.toBeNull();
    expect(unreadTruncate).toHaveClass('pf-v6-u-font-weight-bold');

    const readTruncate = screen.getByText('Instance ready').closest('.pf-v6-c-truncate');
    expect(readTruncate).not.toBeNull();
    expect(readTruncate).not.toHaveClass('pf-v6-u-font-weight-bold');
  });

  it('marks unread announcement copies read with mark all as read', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadEvent, unreadAnnouncementCopy], undefined, (request) =>
      updates.push(request),
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 2 matching unread notifications as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(2));
    expect(updates.map((request) => request.object?.id)).toEqual([
      'notif-event-1',
      'notif-announcement-1',
    ]);
  });

  it('renders severity labels with v6 status tokens instead of palette colors', async () => {
    renderTable([unreadEvent, unreadQuota]);

    await screen.findByText('Quota hard limit reached');
    const critical = screen.getByText('Critical').closest('.pf-v6-c-label');
    expect(critical).toHaveClass('pf-m-danger');
    expect(critical).not.toHaveClass('pf-m-red');

    const warning = screen.getByText('Warning').closest('.pf-v6-c-label');
    expect(warning).toHaveClass('pf-m-warning');
    expect(warning).not.toHaveClass('pf-m-orange');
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

  it('fetches only the first page (shared pagination controls are not built yet)', async () => {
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
    expect(screen.queryByRole('button', { name: 'Go to next page' })).not.toBeInTheDocument();
  });

  it('marks all unread inbox rows when the state filter is read', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadEvent, unreadQuota, readEvent], ['/?state=read'], (request) =>
      updates.push(request),
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 2 matching unread notifications as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(2));
    expect(updates.map((request) => request.object?.id).sort()).toEqual([
      'notif-event-1',
      'notif-quota-1',
    ]);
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
