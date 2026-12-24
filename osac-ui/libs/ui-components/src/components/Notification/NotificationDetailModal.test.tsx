import { create } from '@bufbuild/protobuf';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  type Notification,
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationsDeleteRequest,
  type NotificationsUpdateRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationDetailModal from './NotificationDetailModal';

const NOW_SECONDS = BigInt(Math.floor(Date.now() / 1000));

const makeNotification = (
  id: string,
  kind: NotificationKind,
  state: NotificationState,
  title: string,
  recipientId = 'user-1',
  scope?: NotificationScope,
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: {
      name: id,
      tenant: 'tenant1',
      creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
    },
    spec: {
      kind,
      severity: NotificationSeverity.WARNING,
      type: `osac.notification.${NotificationKind[kind].toLowerCase()}.test`,
      source: kind === NotificationKind.ANNOUNCEMENT ? '' : 'osac-test',
      recipientId,
      scope:
        scope ??
        (kind === NotificationKind.ANNOUNCEMENT
          ? NotificationScope.TENANT
          : NotificationScope.UNSPECIFIED),
      title,
      description: `${title} description`,
      state,
      details: {},
      object:
        kind === NotificationKind.EVENT
          ? { object: { case: 'cluster', value: { id: 'cluster-1' } } }
          : undefined,
    },
  });

const renderModal = (
  notification: Notification,
  onClose = vi.fn(),
  onUpdate?: (request: NotificationsUpdateRequest) => void,
  onDelete?: (request: NotificationsDeleteRequest) => void,
  session?: { role: 'admin' | 'tenant-admin' | 'tenant-user' },
) =>
  render(
    <TestProviders
      session={session}
      transportOverrides={{
        onNotificationUpdate: (request) => {
          onUpdate?.(request);
          return { object: request.object };
        },
        onNotificationDelete: (request) => {
          onDelete?.(request);
          return {};
        },
      }}
    >
      <NotificationDetailModal notification={notification} onClose={onClose} />
    </TestProviders>,
  );

describe('NotificationDetailModal', () => {
  it('renders the description and metadata', () => {
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNSPECIFIED,
        'Planned maintenance',
      ),
    );

    expect(screen.getByRole('dialog', { name: /Planned maintenance/ })).toBeInTheDocument();
    expect(screen.getByText('Planned maintenance description')).toBeInTheDocument();
    expect(screen.getByText('Announcement')).toBeInTheDocument();
    expect(screen.getByText('Tenant')).toBeInTheDocument();
  });

  it('navigates to the related resource from the Open link', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderModal(
      makeNotification(
        'notif-event-1',
        NotificationKind.EVENT,
        NotificationState.UNREAD,
        'Cluster upgrade failed',
      ),
      onClose,
    );

    await user.click(screen.getByRole('button', { name: 'Open cluster' }));

    expect(onClose).toHaveBeenCalled();
  });

  it.each([
    ['event', NotificationKind.EVENT],
    ['quota', NotificationKind.QUOTA],
    ['meter', NotificationKind.METER],
    ['billing', NotificationKind.BILLING],
  ])('marks an unread %s notification as read from the footer', async (_name, kind) => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    const onClose = vi.fn();
    renderModal(
      makeNotification('notif-1', kind, NotificationState.UNREAD, 'Notice'),
      onClose,
      (request) => updates.push(request),
    );

    await user.click(screen.getByRole('button', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
    expect(onClose).toHaveBeenCalled();
  });

  it('shows the State row for an announcement copy like any other row', () => {
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNREAD,
        'Planned maintenance',
      ),
    );

    const dialog = screen.getByRole('dialog', { name: /Planned maintenance/ });
    expect(within(dialog).getByText('State')).toBeInTheDocument();
    expect(within(dialog).getByText('Unread')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Mark as read' })).toBeInTheDocument();
  });

  it('marks an unread announcement copy as read from the footer', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    const onClose = vi.fn();
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNREAD,
        'Planned maintenance',
      ),
      onClose,
      (request) => updates.push(request),
    );

    await user.click(screen.getByRole('button', { name: 'Mark as read' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('notif-announcement-1');
    expect(updates[0].object?.spec?.state).toBe(NotificationState.READ);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
    expect(onClose).toHaveBeenCalled();
  });

  it('offers mark as unread for a read announcement copy', async () => {
    const user = userEvent.setup();
    const updates: NotificationsUpdateRequest[] = [];
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.READ,
        'Planned maintenance',
      ),
      vi.fn(),
      (request) => updates.push(request),
    );

    await user.click(screen.getByRole('button', { name: 'Mark as unread' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.spec?.state).toBe(NotificationState.UNREAD);
    expect(updates[0].updateMask?.paths).toEqual(['spec.state']);
  });

  it('warns that dismissing a master announcement deletes it for its audience', async () => {
    const user = userEvent.setup();
    const deletes: NotificationsDeleteRequest[] = [];
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNSPECIFIED,
        'Planned maintenance',
        '',
      ),
      vi.fn(),
      undefined,
      (request) => deletes.push(request),
      { role: 'tenant-admin' },
    );

    await user.click(screen.getByRole('button', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog', { name: /Dismiss notification?/ });
    expect(
      within(dialog).getByText(
        'This deletes the announcement for everyone in its audience. This cannot be undone.',
      ),
    ).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(deletes[0].id).toBe('notif-announcement-1');
  });

  it('warns that dismissing a personal copy only removes it from the inbox', async () => {
    const user = userEvent.setup();
    const deletes: NotificationsDeleteRequest[] = [];
    renderModal(
      makeNotification(
        'notif-announcement-copy',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNREAD,
        'Planned maintenance',
        'user-1',
        NotificationScope.PLATFORM,
      ),
      vi.fn(),
      undefined,
      (request) => deletes.push(request),
      { role: 'tenant-user' },
    );

    await user.click(screen.getByRole('button', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog', { name: /Dismiss notification?/ });
    expect(
      within(dialog).getByText('This removes the notification from your inbox.'),
    ).toBeInTheDocument();
    const confirm = within(dialog).getByRole('button', { name: 'Dismiss' });
    expect(confirm).toHaveClass('pf-m-primary');
    expect(confirm).not.toHaveClass('pf-m-danger');

    await user.click(confirm);

    await waitFor(() => expect(deletes).toHaveLength(1));
    expect(deletes[0].id).toBe('notif-announcement-copy');
  });

  it('does not let provider admins dismiss tenant-scope announcements', () => {
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNSPECIFIED,
        'Planned maintenance',
        '',
      ),
    );

    expect(screen.queryByRole('button', { name: 'Dismiss' })).not.toBeInTheDocument();
  });
});
