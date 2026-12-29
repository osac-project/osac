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
import { truncatedTextWrappedClass } from '../Primitives/TruncatedText';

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
      // Announcement rows in the inbox are per-user copies addressed to the
      // signed-in user, exactly like any other inbox row.
      recipientId: 'user-1',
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

/** An announcement-kind row for any recipient: '' is the master, a username is that user's copy. */
const makeAnnouncementRow = (
  id: string,
  recipientId: string,
  title = 'Planned maintenance',
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: {
      name: id,
      tenant: 'tenant1',
      creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
    },
    spec: {
      kind: NotificationKind.ANNOUNCEMENT,
      severity: NotificationSeverity.INFO,
      type: 'osac.notification.announcement.broadcast',
      source: '',
      recipientId,
      scope: NotificationScope.TENANT,
      title,
      description: `${title} description`,
      state: NotificationState.UNREAD,
      details: {},
    },
  });

const renderTable = (
  notifications: Notification[],
  routerEntries?: string[],
  onUpdate?: (request: NotificationsUpdateRequest) => void,
) =>
  render(
    <TestProviders
      apiFixtures={{ notifications }}
      session={{ username: 'user-1', tenantId: 'tenant1' }}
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
  it('renders announcement copies and scopes both queries to the caller rows', async () => {
    const filters = new Set<string>();
    render(
      <TestProviders
        apiFixtures={{ notifications: [] }}
        session={{ username: 'user-1', tenantId: 'tenant1' }}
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
    // Both queries carry the caller's recipient guard — no kinds clause — so
    // the mark-all count and the inbox agree.
    expect(filters).toEqual(
      new Set([
        'this.spec.recipient_id == "user-1"',
        'this.spec.recipient_id == "user-1" && this.spec.state == 1',
      ]),
    );
  });

  it('caps wrapped titles with the shared clamp, not a scroll box', async () => {
    renderTable([unreadEvent, unreadAnnouncementCopy]);

    const title = await screen.findByText('Quota hard limit reached');
    expect(title).toHaveClass(truncatedTextWrappedClass);
    expect(title.style.getPropertyValue('--truncated-text-max-lines')).toBe('2');

    // The bespoke max-height + overflow scroll box is gone.
    expect(document.querySelector('.inbox-table__wrapped')).toBeNull();
  });

  it('renders the announcement pill before the title so wrapped titles never push it below', async () => {
    renderTable([unreadAnnouncementCopy]);

    await screen.findByText('Planned maintenance');
    const pill = screen.getByText('Announcement');
    const title = screen.getByText('Planned maintenance');
    // The pill leads the row: compare the flex children's DOM order.
    expect(pill.compareDocumentPosition(title)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  });

  it('drops the dead Source column', async () => {
    renderTable([unreadEvent, unreadAnnouncementCopy]);

    await screen.findByText('Quota hard limit reached');
    // Every row rendered an em dash: announcements have no source and no
    // other kind exists on the lab yet. The detail modal shows the source
    // properly, so the column is gone until the data is real.
    expect(screen.queryByRole('columnheader', { name: 'Source' })).not.toBeInTheDocument();
    expect(screen.queryByText('osac-test')).not.toBeInTheDocument();
    expect(screen.queryByText('—')).not.toBeInTheDocument();
  });

  it('marks an announcement copy as read like any other row', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderTable([unreadAnnouncementCopy], undefined, (request) => updates.push(request));

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Planned maintenance' }),
    );
    // Announcement copies are normal inbox rows: the mark actions are offered
    // and behave exactly like every other row's.
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-announcement-1');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
    // The single-row toast follows the bulk pattern and carries the count.
    expect(await screen.findByText('Marked 1 notification as read')).toBeInTheDocument();
  });

  it('marks only the caller copies when a master has several recipients unread copies', async () => {
    const user = userEvent.setup();
    // The deployed defect: a tenant admin confirmed "Mark 2", the toast said
    // "Marked 3", and another user's copy flipped tenant-wide. The server
    // composes its announcement visibility arm into every bulk update, so
    // the operation's filter must pin the caller — and the dialog's count
    // and the server's count must agree.
    render(
      <TestProviders
        apiFixtures={{
          notifications: [
            unreadEvent,
            makeAnnouncementRow('notif-own-copy', 'user-1'),
            makeAnnouncementRow('notif-bob-copy', 'bob'),
            makeAnnouncementRow('notif-master', ''),
          ],
        }}
        session={{ username: 'user-1', tenantId: 'tenant1', role: 'tenant-admin' }}
      >
        <InboxTable />
      </TestProviders>,
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 2 matching unread notifications as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    // The dialog counted the caller's two unread rows (own event + own copy);
    // the real bulk handler reports the same two — bob's copy and the master
    // never match — so the toast carries the count the dialog promised.
    expect(await screen.findByText('Marked 2 notifications as read')).toBeInTheDocument();
  });

  it('marks all unread rows read with one bulk update and toasts the count', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    render(
      <TestProviders
        apiFixtures={{ notifications: [unreadEvent, unreadAnnouncementCopy] }}
        session={{ username: 'user-1', tenantId: 'tenant1' }}
        transportOverrides={{
          onNotificationUpdate: (request) => {
            updates.push(request);
            return { count: 2 };
          },
        }}
      >
        <InboxTable />
      </TestProviders>,
    );

    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 2 matching unread notifications as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    // One RPC: the caller's own unread predicate as the bulk filter,
    // spec.state masked, no enumerated rows.
    expect(updates[0].filter).toBe('this.spec.recipient_id == "user-1" && this.spec.state == 1');
    expect(updates[0].object?.id).toBe('');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
    expect(await screen.findByText('Marked 2 notifications as read')).toBeInTheDocument();
  });

  it('marks only the unread rows in the active filter', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    render(
      <TestProviders
        apiFixtures={{ notifications: [unreadEvent, unreadQuota, readEvent] }}
        session={{ username: 'user-1', tenantId: 'tenant1' }}
        routerEntries={['/?severity=critical']}
        transportOverrides={{
          onNotificationUpdate: (request) => {
            updates.push(request);
            return { count: 1 };
          },
        }}
      >
        <InboxTable />
      </TestProviders>,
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
    expect(updates[0].filter).toBe(
      'this.spec.recipient_id == "user-1" && this.spec.state == 1 && this.spec.severity in [3]',
    );
  });

  it('marks the unread rows matching the other filters from the Read tab', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    render(
      <TestProviders
        apiFixtures={{ notifications: [unreadEvent, readEvent] }}
        session={{ username: 'user-1', tenantId: 'tenant1' }}
        routerEntries={['/?state=read']}
        transportOverrides={{
          onNotificationUpdate: (request) => {
            updates.push(request);
            return { count: 1 };
          },
        }}
      >
        <InboxTable />
      </TestProviders>,
    );

    // The Read tab lists only the read row…
    expect(await screen.findByText('Instance ready')).toBeInTheDocument();
    expect(screen.queryByText('Quota hard limit reached')).not.toBeInTheDocument();

    // …but the unread row still matches the other filters, so the button stays
    // enabled and the bulk filter never carries the tab's state clause.
    const markAll = screen.getByRole('button', { name: 'Mark all as read' });
    await waitFor(() => expect(markAll).toBeEnabled());
    await user.click(markAll);

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 1 matching unread notification as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].filter).toBe('this.spec.recipient_id == "user-1" && this.spec.state == 1');
  });

  it('renders severity labels with the project palette colors', async () => {
    renderTable([unreadEvent, unreadQuota]);

    await screen.findByText('Quota hard limit reached');
    const critical = screen.getByText('Critical').closest('.pf-v6-c-label');
    expect(critical).toHaveClass('pf-m-red');
    expect(critical).not.toHaveClass('pf-m-danger');

    const warning = screen.getByText('Warning').closest('.pf-v6-c-label');
    expect(warning).toHaveClass('pf-m-orange');
    expect(warning).not.toHaveClass('pf-m-warning');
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

  it('dismisses a row through the SSAR-gated action', async () => {
    const user = userEvent.setup();
    render(
      <TestProviders
        apiFixtures={{ notifications: [unreadEvent] }}
        session={{ username: 'user-1', tenantId: 'tenant1' }}
      >
        <InboxTable />
      </TestProviders>,
    );

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    // The dismiss action appears once the SelfSubjectAccessReview resolves.
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog', { name: /Dismiss notification?/ });
    expect(
      within(dialog).getByText('This removes the notification only for you.'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    expect(await screen.findByText('Notification dismissed')).toBeInTheDocument();
    // The row is gone: the mock deleted it and the list refetched.
    await waitFor(() =>
      expect(screen.queryByText('Quota hard limit reached')).not.toBeInTheDocument(),
    );
  });

  it('paginates with the shared controls', async () => {
    const user = userEvent.setup();
    const notifications = Array.from({ length: 21 }, (_, index) =>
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
    expect(screen.queryByText('Notification 21')).not.toBeInTheDocument();

    const [nextPage] = screen.getAllByRole('button', { name: 'Go to next page' });
    await user.click(nextPage);

    expect(await screen.findByText('Notification 21')).toBeInTheDocument();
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
