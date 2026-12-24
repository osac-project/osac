import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Page } from '@patternfly/react-core';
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
} from '@osac/types';
import { notificationsPathForRole } from '@osac/ui-components/components/Notification/notifications';
import type { UserRole } from '@osac/ui-components/shellTypes';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationBell from './NotificationBell';
import NotificationCenter from './NotificationCenter';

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
      // Announcement rows in the drawer are per-user copies addressed to the
      // signed-in user, exactly like any other row; masters stay out.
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
const tenantAnnouncement = makeNotification(
  'notif-announcement-1',
  NotificationKind.ANNOUNCEMENT,
  NotificationState.UNREAD,
  NotificationSeverity.WARNING,
  'Planned maintenance',
  7200n,
);

const NotificationHarness = ({
  notifications,
  role,
  onNotificationList,
  onNotificationUpdate,
}: {
  notifications: Notification[];
  role: UserRole;
  onNotificationList?: MockTransportOverrides['onNotificationList'];
  onNotificationUpdate?: MockTransportOverrides['onNotificationUpdate'];
}) => {
  const [isOpen, setIsOpen] = useState(false);
  const notificationsPath = notificationsPathForRole(role);

  return (
    <TestProviders
      apiFixtures={{ notifications }}
      session={{ role }}
      transportOverrides={{
        onNotificationList,
        onNotificationUpdate,
      }}
    >
      <Page
        masthead={
          <NotificationBell isExpanded={isOpen} onToggle={() => setIsOpen((current) => !current)} />
        }
        notificationDrawer={
          notificationsPath ? (
            <NotificationCenter onClose={() => setIsOpen(false)} open={isOpen} />
          ) : undefined
        }
        isNotificationDrawerExpanded={isOpen}
      >
        <div>Page content</div>
      </Page>
    </TestProviders>
  );
};

const renderBell = (
  notifications: Notification[],
  role: UserRole = 'tenant-user',
  onNotificationList?: MockTransportOverrides['onNotificationList'],
  onNotificationUpdate?: MockTransportOverrides['onNotificationUpdate'],
) =>
  render(
    <NotificationHarness
      notifications={notifications}
      role={role}
      onNotificationList={onNotificationList}
      onNotificationUpdate={onNotificationUpdate}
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

describe('NotificationBell', () => {
  it('shows no badge when there are no unread notifications', async () => {
    renderBell([readEvent]);

    expect(await screen.findByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.queryByText('99+')).not.toBeInTheDocument();
  });

  it('counts unread event, quota, meter, and billing notifications', async () => {
    renderBell([unreadEvent, unreadQuota, unreadMeter, unreadBilling, readEvent]);

    expect(
      await screen.findByRole('button', { name: 'Notifications, 4 unread' }),
    ).toBeInTheDocument();
    expect(screen.getByText('4')).toBeInTheDocument();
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

  it('shows the bell to provider admins with the provider route', async () => {
    renderBell([], 'admin');

    expect(await screen.findByRole('button', { name: 'Notifications' })).toBeInTheDocument();
  });

  it('hides the bell from tenant IdP managers without a notifications route', () => {
    renderBell([], 'tenant-idp-manager');

    expect(screen.queryByRole('button', { name: /Notifications/ })).not.toBeInTheDocument();
  });

  it('lists every inbox kind and announcements, and counts all unread rows', async () => {
    renderBell([unreadEvent, unreadQuota, unreadMeter, unreadBilling, tenantAnnouncement]);

    await openBell(5);

    expect(await screen.findByRole('heading', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.getByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.getByText('Quota warning')).toBeInTheDocument();
    expect(screen.getByText('Meter threshold')).toBeInTheDocument();
    expect(screen.getByText('Billing balance low')).toBeInTheDocument();
    expect(screen.getByText('Planned maintenance')).toBeInTheDocument();
  });

  it('offers no read actions for rows without a state', async () => {
    const user = userEvent.setup();
    const stateless = makeNotification(
      'notif-stateless',
      NotificationKind.EVENT,
      NotificationState.UNSPECIFIED,
      NotificationSeverity.INFO,
      'Stateless row',
      60n,
    );
    renderBell([stateless]);

    await openBell(0);
    await user.click(await screen.findByRole('button', { name: 'Actions for Stateless row' }));

    expect(screen.queryByRole('menuitem', { name: 'Mark as read' })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Mark as unread' })).not.toBeInTheDocument();
  });

  it('excludes master announcements from the drawer', async () => {
    renderBell([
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

    await openBell(1);

    expect(await screen.findByText('Quota hard limit reached')).toBeInTheDocument();
    expect(screen.queryByText('Planned maintenance')).not.toBeInTheDocument();
  });

  it.each([
    ['event', unreadEvent, 'Quota hard limit reached'],
    ['quota', unreadQuota, 'Quota warning'],
    ['meter', unreadMeter, 'Meter threshold'],
    ['billing', unreadBilling, 'Billing balance low'],
  ])('offers read actions for %s notifications', async (_kind, notification, title) => {
    const user = userEvent.setup();
    renderBell([notification]);

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: `Actions for ${title}` }));

    expect(await screen.findByRole('menuitem', { name: 'Mark as read' })).toBeInTheDocument();
  });

  it('shows an announcement copy like any other row', async () => {
    const user = userEvent.setup();
    const updates: { id?: string; state?: NotificationState }[] = [];
    renderBell([tenantAnnouncement], 'tenant-user', undefined, (request) => {
      updates.push({ id: request.object?.id, state: request.object?.spec?.state });
      return { object: request.object };
    });

    await openBell(1);

    const item = (await screen.findByText('Planned maintenance')).closest('li');
    expect(item).not.toBeNull();
    expect(item).not.toHaveClass('pf-m-read');
    // Read state comes from spec.state, with no announcement special case.
    expect(within(item as HTMLElement).getByText('Unread')).toBeInTheDocument();
    // The purple Announcement pill is still rendered.
    expect(within(item as HTMLElement).getAllByText('Announcement').length).toBeGreaterThan(0);

    await user.click(screen.getByRole('button', { name: 'Actions for Planned maintenance' }));
    // The copy is the user's own row, so dismiss is offered without scope rules.
    expect(await screen.findByRole('menuitem', { name: 'Dismiss' })).toBeInTheDocument();
    await user.click(await screen.findByRole('menuitem', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0]).toEqual({ id: 'notif-announcement-1', state: NotificationState.READ });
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
    ).toBe('2');
  });

  it('offers dismiss actions as normal actions, not danger', async () => {
    const user = userEvent.setup();
    renderBell([unreadEvent]);

    await openBell(1);
    await user.click(
      await screen.findByRole('button', { name: 'Actions for Quota hard limit reached' }),
    );
    const dismiss = await screen.findByRole('menuitem', { name: 'Dismiss' });
    expect(dismiss.closest('li')).not.toHaveClass('pf-m-danger');

    await user.keyboard('{Escape}');
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    const dismissAll = await screen.findByRole('menuitem', { name: 'Dismiss all' });
    expect(dismissAll.closest('li')).not.toHaveClass('pf-m-danger');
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

  it('opens the detail modal with the updated read state', async () => {
    const user = userEvent.setup();
    renderBell([unreadQuota]);

    await openBell(1);
    await user.click(await screen.findByText('Quota warning'));

    const dialog = await screen.findByRole('dialog', { name: /Quota warning/ });
    await waitFor(() => expect(within(dialog).getByText('Read')).toBeInTheDocument());
  });

  it('keeps the clear-all dialog open and reports a failed refresh', async () => {
    const user = userEvent.setup();
    // The refetch of the server-side dismiss filter is the call that must fail here;
    // the badge/section queries (limit 1 or severity filters) stay healthy.
    renderBell([unreadEvent], 'tenant-user', (request) => {
      if (request.filter?.includes('this.spec.kind in') && request.limit !== 1) {
        return Promise.reject(new Error('refresh failed'));
      }
      if (request.limit === 1) {
        return { items: [unreadEvent], size: 1, total: 1 };
      }
      return { items: [unreadEvent], size: 1, total: 1 };
    });

    await openBell(1);
    await user.click(await screen.findByRole('button', { name: 'Notification actions' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss all' }));

    const dialog = await screen.findByRole('dialog', { name: /Dismiss all?/ });
    const confirm = within(dialog).getByRole('button', { name: 'Dismiss all' });
    expect(confirm).toHaveClass('pf-m-primary');
    expect(confirm).not.toHaveClass('pf-m-danger');
    await user.click(confirm);

    expect(await within(dialog).findByText('Failed to dismiss notifications')).toBeInTheDocument();
    expect(screen.queryByText(/Dismissed \d+ notification/)).not.toBeInTheDocument();
  });
});
