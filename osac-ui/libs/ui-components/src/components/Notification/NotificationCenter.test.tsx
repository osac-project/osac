import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { Page } from '@patternfly/react-core';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type Notification,
  Notifications,
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationsDeleteRequest,
  type NotificationsUpdateRequest,
} from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationBell from './NotificationBell';
import NotificationCenter from './NotificationCenter';
import { formatTimestamp } from '../Primitives/dateFormat';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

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
      // Announcement copies in the drawer are per-user rows addressed to the
      // signed-in user; masters have no recipient.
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
const tenantAnnouncementCopy = makeNotification(
  'notif-announcement-1',
  NotificationKind.ANNOUNCEMENT,
  NotificationState.UNREAD,
  NotificationSeverity.WARNING,
  'Planned maintenance',
  7200n,
);
// A master announcement its managing admin can list but never sees here.
const masterAnnouncement = makeNotification(
  'notif-announcement-master',
  NotificationKind.ANNOUNCEMENT,
  NotificationState.UNREAD,
  NotificationSeverity.CRITICAL,
  'Master maintenance',
  30n,
  '',
);

interface NotificationHarnessProps {
  notifications: Notification[];
  role: UserRole;
  onClose: () => void;
  onNotificationList?: MockTransportOverrides['onNotificationList'];
  onNotificationUpdate?: MockTransportOverrides['onNotificationUpdate'];
  onNotificationDelete?: MockTransportOverrides['onNotificationDelete'];
  onSelfSubjectAccessReview?: MockTransportOverrides['onSelfSubjectAccessReview'];
}

/** Mirrors the AppShell wiring: one route gate for the bell and the drawer. */
const NotificationHarness = ({
  notifications,
  role,
  onClose,
  onNotificationList,
  onNotificationUpdate,
  onNotificationDelete,
  onSelfSubjectAccessReview,
}: NotificationHarnessProps) => {
  return (
    <TestProviders
      apiFixtures={{ notifications }}
      session={{ role, username: 'user-1', tenantId: 'tenant1' }}
      transportOverrides={{
        onNotificationList,
        onNotificationUpdate,
        onNotificationDelete,
        onSelfSubjectAccessReview,
      }}
    >
      <HarnessBody role={role} onClose={onClose} />
    </TestProviders>
  );
};

/** The same gate as the shell, evaluated inside the session: tenant roles
 * bypass, everyone else needs the notifications List review. */
const HarnessBody = ({ role, onClose }: { role: UserRole; onClose: () => void }) => {
  const [isOpen, setIsOpen] = useState(false);
  const closeDrawer = () => {
    onClose();
    setIsOpen(false);
  };
  const notificationsRouteByRole = role === 'tenant-admin' || role === 'tenant-user';
  const { allowed: canListNotifications } = usePermissions(Notifications, 'list');
  const hasNotificationsRoute = notificationsRouteByRole || canListNotifications;

  return (
    <Page
      masthead={
        hasNotificationsRoute ? (
          <NotificationBell isExpanded={isOpen} onToggle={() => setIsOpen((current) => !current)} />
        ) : undefined
      }
      notificationDrawer={
        hasNotificationsRoute ? (
          <NotificationCenter onClose={closeDrawer} open={isOpen} />
        ) : undefined
      }
      isNotificationDrawerExpanded={isOpen}
    >
      <div>Page content</div>
    </Page>
  );
};

interface RenderBellOverrides {
  onNotificationList?: MockTransportOverrides['onNotificationList'];
  onNotificationUpdate?: MockTransportOverrides['onNotificationUpdate'];
  onNotificationDelete?: MockTransportOverrides['onNotificationDelete'];
  onSelfSubjectAccessReview?: MockTransportOverrides['onSelfSubjectAccessReview'];
}

const renderBell = (
  notifications: Notification[],
  role: UserRole = 'tenant-user',
  overrides: RenderBellOverrides = {},
  onClose: () => void = vi.fn(),
) =>
  render(
    <NotificationHarness
      notifications={notifications}
      role={role}
      onClose={onClose}
      {...overrides}
    />,
  );

const openBell = async (unread = 1) => {
  const user = userEvent.setup();
  let label: string;
  if (unread === 0) {
    label = 'Notifications';
  } else if (unread === 1) {
    label = 'Notifications, 1 unread';
  } else {
    label = `Notifications, ${unread} unread`;
  }
  await user.click(await screen.findByRole('button', { name: label }));
  return user;
};

const drawerRoot = () => document.querySelector('.pf-v6-c-drawer');

describe('NotificationBell', () => {
  it('shows no badge when there are no unread notifications', async () => {
    renderBell([readEvent]);

    expect(await screen.findByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.queryByText('99+')).not.toBeInTheDocument();
  });

  it('counts unread event, quota, and billing notifications', async () => {
    renderBell([unreadEvent, unreadQuota, unreadBilling, readEvent]);

    expect(
      await screen.findByRole('button', { name: 'Notifications, 3 unread' }),
    ).toBeInTheDocument();
    expect(screen.getByText('3')).toBeInTheDocument();
  });

  it('caps the badge at 99+', async () => {
    const notifications = Array.from({ length: 150 }, (_, index) =>
      makeNotification(
        `notif-${index}`,
        NotificationKind.EVENT,
        NotificationState.UNREAD,
        NotificationSeverity.INFO,
        `Notification ${index + 1}`,
        BigInt(index),
      ),
    );
    renderBell(notifications);

    expect(await screen.findByText('99+')).toBeInTheDocument();
  });

  it.each(['admin', 'tenant-idp-manager'] as const)(
    'hides the bell from %s users without a notifications route',
    (role) => {
      renderBell([], role);

      expect(screen.queryByRole('button', { name: /Notifications/ })).not.toBeInTheDocument();
    },
  );

  it('scopes every query to the caller rows — severity clauses never ride the default scope', async () => {
    const filters = new Set<string>();
    renderBell([], 'tenant-user', {
      onNotificationList: (request) => {
        filters.add(request.filter ?? '');
        return { items: [], size: 0, total: 0 };
      },
    });

    await openBell(0);

    expect(filters).toEqual(
      new Set([
        'this.spec.recipient_id == "user-1" && this.spec.severity in [3]',
        'this.spec.recipient_id == "user-1" && this.spec.severity in [0, 1, 2]',
        'this.spec.recipient_id == "user-1" && this.spec.state == 1',
        'this.spec.recipient_id == "user-1"',
      ]),
    );
    expect(await screen.findByText('No notifications yet')).toBeInTheDocument();
    expect(screen.getByText('You are all caught up.')).toBeInTheDocument();
  });

  it('lists every inbox kind and announcement copies, and never the masters', async () => {
    renderBell(
      [unreadEvent, unreadQuota, unreadBilling, tenantAnnouncementCopy, masterAnnouncement],
      'tenant-admin',
    );

    await openBell(4);

    expect(screen.getByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.getByText('Quota warning')).toBeInTheDocument();
    expect(screen.getByText('Billing balance low')).toBeInTheDocument();
    expect(screen.getByText('Planned maintenance')).toBeInTheDocument();
    expect(screen.queryByText('Master maintenance')).not.toBeInTheDocument();
  });

  it('renders the unread rows in their severity sections', async () => {
    renderBell([unreadEvent, unreadQuota, unreadBilling]);

    await openBell(3);

    const critical = screen
      .getByRole('list', { name: 'Critical notifications' })
      .closest('section');
    expect(critical).not.toBeNull();
    expect(
      within(critical as HTMLElement).getByText('Quota hard limit reached'),
    ).toBeInTheDocument();

    const other = screen.getByRole('list', { name: 'Other notifications' }).closest('section');
    expect(other).not.toBeNull();
    expect(within(other as HTMLElement).getByText('Quota warning')).toBeInTheDocument();
    expect(within(other as HTMLElement).getByText('Billing balance low')).toBeInTheDocument();
    expect(
      within(other as HTMLElement).queryByText('Quota hard limit reached'),
    ).not.toBeInTheDocument();
  });
});

describe('NotificationCenter', () => {
  beforeEach(() => {
    mockNavigate.mockClear();
  });

  it.each([
    ['event', unreadEvent, 'Quota hard limit reached'],
    ['quota', unreadQuota, 'Quota warning'],
    ['billing', unreadBilling, 'Billing balance low'],
  ])('offers read actions for %s notifications', async (_kind, notification, title) => {
    const user = userEvent.setup();
    renderBell([notification], 'tenant-user', {
      onNotificationUpdate: (request) => {
        return { object: request.object };
      },
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: `Actions for ${title}` }));

    expect(await screen.findByRole('menuitem', { name: 'Mark as read' })).toBeInTheDocument();
  });

  it('marks a row read through the shared row actions', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderBell([unreadQuota], 'tenant-user', {
      onNotificationUpdate: (request) => {
        updates.push(request);
        return { object: request.object };
      },
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Actions for Quota warning' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-quota-1');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
    expect(updates[0].filter).toBeUndefined();
  });

  it('shows an announcement copy like any other row', async () => {
    renderBell([tenantAnnouncementCopy]);

    await openBell(1);

    const item = (await screen.findByText('Planned maintenance')).closest('li');
    expect(item).not.toBeNull();
    expect(item).not.toHaveClass('pf-m-read');
    // Read state comes from spec.state, with no announcement special case.
    expect(within(item as HTMLElement).getByText('Unread')).toBeInTheDocument();
    // No badge; an announcement copy is indistinguishable from any other row.
    expect(within(item as HTMLElement).queryByText('Announcement')).not.toBeInTheDocument();
  });

  it('navigates to the detail page on item click without changing state', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderBell([unreadQuota], 'tenant-user', {
      onNotificationUpdate: (request) => {
        updates.push(request);
        return { object: request.object };
      },
    });

    await openBell(1);
    await user.click(await screen.findByText('Quota warning'));

    // The row click navigates to the notification's detail page; nothing is
    // marked yet — the page marks it read on open.
    expect(mockNavigate).toHaveBeenCalledWith('/notifications/notif-quota-1');
    expect(updates).toHaveLength(0);
  });

  it('marks all unread rows read with one bulk update and toasts the count', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderBell([unreadEvent, unreadQuota, unreadBilling, tenantAnnouncementCopy], 'tenant-user', {
      onNotificationUpdate: (request) => {
        updates.push(request);
        return { count: 4 };
      },
    });

    await openBell(4);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Mark all as read' }));

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Mark 4 matching unread notifications as read?'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Mark all as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    // One RPC: the recipient-guarded unread predicate as the bulk filter, no
    // enumerated rows — the same request the inbox's mark-all sends.
    expect(updates[0].filter).toBe('this.spec.recipient_id == "user-1" && this.spec.state == 1');
    expect(updates[0].object?.id).toBe('');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
  });

  it('deletes all rows with one bulk delete and toasts the response count', async () => {
    const user = userEvent.setup();
    const deletes: NotificationsDeleteRequest[] = [];
    renderBell([unreadEvent, readEvent], 'tenant-user', {
      onNotificationDelete: (request) => {
        deletes.push(request);
        return { count: 2 };
      },
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete all' }));

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText('Delete 2 notifications? This removes them only for you.'),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Delete all' }));

    await waitFor(() => expect(deletes).toHaveLength(1));
    // One RPC: the recipient guard is the whole deletable filter; the
    // response count drives the toast — no client-side arithmetic.
    expect(deletes[0].filter).toBe('this.spec.recipient_id == "user-1"');
    expect(await screen.findByText('Deleted 2 notifications')).toBeInTheDocument();
  });

  it('keeps the delete-all dialog open and shows the mutation error on failure', async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent, readEvent], 'tenant-user', {
      onNotificationDelete: () => {
        throw new ConnectError('bulk delete failed', Code.Internal);
      },
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete all' }));

    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Delete all' }));

    expect(
      await within(dialog).findByText('Failed to delete all notifications'),
    ).toBeInTheDocument();
    expect(within(dialog).getByText('bulk delete failed')).toBeInTheDocument();
    expect(screen.queryByText(/Deleted \d+ notification/)).not.toBeInTheDocument();
  });

  it('hides the bulk delete behind the delete review like the row action', async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent, readEvent], 'tenant-user', {
      onSelfSubjectAccessReview: () => ({ object: { status: { allowed: false } } }),
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));

    expect(await screen.findByRole('menuitem', { name: 'Mark all as read' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Delete all' })).not.toBeInTheDocument();
  });

  it('deletees a row through the shared SSAR-gated action', async () => {
    const user = userEvent.setup();
    const deletes: NotificationsDeleteRequest[] = [];
    renderBell([unreadEvent], 'tenant-user', {
      onNotificationDelete: (request) => {
        deletes.push(request);
        return { count: 1 };
      },
    });

    await openBell(1);
    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));

    const dialog = await screen.findByRole('dialog', { name: /Delete notification?/ });
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));

    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(deletes[0].id).toBe('notif-event-1');
    expect(deletes[0].filter).toBeUndefined();
    expect(await screen.findByText('Notification deleted')).toBeInTheDocument();
  });

  it('uses server paging for both sections', async () => {
    const critical = Array.from({ length: 15 }, (_, index) =>
      makeNotification(
        `critical-${index}`,
        NotificationKind.EVENT,
        NotificationState.READ,
        NotificationSeverity.CRITICAL,
        `Critical ${index + 1}`,
        BigInt(index),
      ),
    );
    const other = Array.from({ length: 15 }, (_, index) =>
      makeNotification(
        `other-${index}`,
        NotificationKind.EVENT,
        NotificationState.READ,
        NotificationSeverity.INFO,
        `Other ${index + 1}`,
        BigInt(index),
      ),
    );
    renderBell([...critical, ...other]);

    await openBell(0);

    expect(await screen.findByText('Critical 1')).toBeInTheDocument();
    expect(screen.getByText('Critical 10')).toBeInTheDocument();
    expect(screen.queryByText('Critical 11')).not.toBeInTheDocument();
    expect(screen.getByText('Other 1')).toBeInTheDocument();
    expect(screen.getByText('Other 10')).toBeInTheDocument();
    expect(screen.queryByText('Other 11')).not.toBeInTheDocument();
  });

  it("hides a group's rows when its toggle collapses it", async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent, unreadQuota]);

    await openBell(2);

    const criticalToggle = screen.getByRole('button', { name: /Critical/ });
    expect(criticalToggle).toHaveAttribute('aria-expanded', 'true');

    await user.click(criticalToggle);

    // PatternFly's CSS never hides group children, so the drawer renders the
    // list only while the group is expanded; the section shrinks to its
    // header instead of keeping a lying collapsed state.
    expect(screen.queryByRole('list', { name: 'Critical notifications' })).not.toBeInTheDocument();
    expect(screen.queryByText('Quota hard limit reached')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Critical/ })).toHaveAttribute(
      'aria-expanded',
      'false',
    );
    // The untouched group keeps its rows.
    expect(screen.getByRole('list', { name: 'Other notifications' })).toBeInTheDocument();
    expect(screen.getByText('Quota warning')).toBeInTheDocument();
  });

  it("brings a collapsed group's rows back on expand", async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent]);

    await openBell(1);
    await user.click(screen.getByRole('button', { name: /Critical/ }));
    expect(screen.queryByRole('list', { name: 'Critical notifications' })).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /Critical/ }));

    expect(await screen.findByRole('list', { name: 'Critical notifications' })).toBeInTheDocument();
    expect(screen.getByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Critical/ })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
  });

  it('keeps the group count badge while collapsed', async () => {
    const user = userEvent.setup();
    const secondCritical = makeNotification(
      'notif-event-3',
      NotificationKind.EVENT,
      NotificationState.UNREAD,
      NotificationSeverity.CRITICAL,
      'Cluster unreachable',
      90n,
    );
    renderBell([unreadEvent, secondCritical]);

    await openBell(2);
    await user.click(screen.getByRole('button', { name: /Critical/ }));

    // The count badge rides the toggle, so the tally survives the collapse.
    const toggle = screen.getByRole('button', { name: /Critical/ });
    expect(within(toggle).getByText('2')).toBeInTheDocument();
  });

  it('shows the same absolute timestamp the inbox table shows', async () => {
    renderBell([unreadQuota]);

    await openBell(1);

    const item = screen.getByText('Quota warning').closest('li');
    const created = new Date(Number(NOW_SECONDS - 60n) * 1000);
    const time = within(item as HTMLElement).getByText(formatTimestamp(created));
    // One timestamp format across surfaces: the shared absolute Timestamp,
    // never a relative age.
    expect(time.tagName).toBe('TIME');
    expect(time).toHaveAttribute('dateTime', created.toISOString());
    expect(within(item as HTMLElement).queryByText(/ago/)).not.toBeInTheDocument();
  });

  it('truncates long titles in the drawer', async () => {
    const longTitle =
      'A very long notification title that goes on and on and would otherwise stretch the drawer layout';
    const longNotification = makeNotification(
      'notif-long-1',
      NotificationKind.EVENT,
      NotificationState.UNREAD,
      NotificationSeverity.INFO,
      longTitle,
      240n,
    );
    renderBell([longNotification]);

    await openBell(1);

    const heading = (await screen.findByText(longTitle)).closest('h2');
    expect(heading).toHaveClass('pf-m-truncate');
    expect(
      heading?.style.getPropertyValue(
        '--pf-v6-c-notification-drawer__list-item-header-title--max-lines',
      ),
    ).toBe('1');
  });

  it('closes the drawer on Escape when no dialog is open', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderBell([unreadEvent], 'tenant-user', {}, onClose);

    await openBell(1);
    expect(drawerRoot()).toHaveClass('pf-m-expanded');
    await user.keyboard('{Escape}');

    expect(onClose).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(drawerRoot()).not.toHaveClass('pf-m-expanded'));
  });

  it('closes an open row menu on Escape without closing the drawer', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderBell([unreadEvent], 'tenant-user', {}, onClose);

    await openBell(1);
    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    expect(await screen.findByRole('menu')).toBeInTheDocument();

    await user.keyboard('{Escape}');

    await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(drawerRoot()).toHaveClass('pf-m-expanded');

    // A second Escape, with no menu left, closes the drawer.
    await user.keyboard('{Escape}');
    expect(onClose).toHaveBeenCalledTimes(1);
    await waitFor(() => expect(drawerRoot()).not.toHaveClass('pf-m-expanded'));
  });

  it('closes an open header menu on Escape without closing the drawer', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderBell([unreadEvent], 'tenant-user', {}, onClose);

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    expect(await screen.findByRole('menu')).toBeInTheDocument();

    await user.keyboard('{Escape}');

    await waitFor(() => expect(screen.queryByRole('menu')).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(drawerRoot()).toHaveClass('pf-m-expanded');
  });

  it('closes the first row menu when a second one opens', async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent, unreadQuota], 'tenant-user');

    await openBell(2);
    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    expect(await screen.findByRole('menu')).toBeInTheDocument();

    await user.click(await screen.findByRole('button', { name: 'Actions for Quota warning' }));

    // Exactly one menu is open: the kebab click handed the open state over
    // instead of stacking a second menu.
    await waitFor(() => expect(screen.getAllByRole('menu')).toHaveLength(1));
  });

  it('gives Escape to an open dialog instead of the drawer', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderBell([unreadEvent, readEvent], 'tenant-user', {}, onClose);

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete all' }));

    await screen.findByRole('dialog');
    await user.keyboard('{Escape}');

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(onClose).not.toHaveBeenCalled();
    expect(drawerRoot()).toHaveClass('pf-m-expanded');
  });

  it('offers delete actions as normal actions, not danger', async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent]);

    await openBell(1);
    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    const deleteItem = await screen.findByRole('menuitem', { name: 'Delete' });
    expect(deleteItem.closest('li')).not.toHaveClass('pf-m-danger');
  });

  it('closes the drawer and navigates to the inbox on View all notifications', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderBell([unreadEvent], 'tenant-user', {}, onClose);

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'View all notifications' }));

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(mockNavigate).toHaveBeenCalledWith('/notifications');
    await waitFor(() => expect(drawerRoot()).not.toHaveClass('pf-m-expanded'));
  });
});
