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
  recipientId = kind === NotificationKind.ANNOUNCEMENT ? '' : 'user-1',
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
        kind === NotificationKind.ANNOUNCEMENT
          ? NotificationScope.TENANT
          : NotificationScope.UNSPECIFIED,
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
  ssarAllowed = true,
  session?: { role: 'admin' | 'tenant-admin' | 'tenant-user' },
) => {
  let ssarCalls = 0;
  const view = render(
    <TestProviders
      session={session}
      transportOverrides={{
        onSelfSubjectAccessReview: () => {
          ssarCalls += 1;
          return { object: { status: { allowed: ssarAllowed } } };
        },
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
  return { ...view, ssarCalls: () => ssarCalls };
};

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

  it('shows the read state row for an announcement copy', () => {
    renderModal(
      makeNotification(
        'notif-announcement-2',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.READ,
        'Planned maintenance',
        'user-1',
      ),
    );

    // The kebab marks announcement copies read and unread like any other
    // row; the modal's State row agrees instead of hiding it.
    expect(screen.getByText('State')).toBeInTheDocument();
    expect(screen.getByText('Read')).toBeInTheDocument();
  });

  it('signals severity once: the alert-toned header, not a chip row', () => {
    renderModal(
      makeNotification(
        'notif-event-1',
        NotificationKind.EVENT,
        NotificationState.UNREAD,
        'Cluster upgrade failed',
      ),
    );

    // The header keeps the severity tone, matching the drawer's emphasis...
    expect(document.querySelector('.pf-v6-c-modal-box__title-icon')).not.toBeNull();
    // ...and the redundant Severity chip row is gone.
    expect(screen.queryByText('Severity')).not.toBeInTheDocument();
    expect(screen.queryByText('Warning')).not.toBeInTheDocument();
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
    // The single-row toast follows the bulk pattern and carries the count.
    expect(await screen.findByText('Marked 1 notification as read')).toBeInTheDocument();
  });

  it('does not offer read actions for announcements', () => {
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNSPECIFIED,
        'Planned maintenance',
      ),
    );

    expect(screen.queryByRole('button', { name: 'Mark as read' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Mark as unread' })).not.toBeInTheDocument();
  });

  it('warns that dismissing an announcement deletes it for its audience', async () => {
    const user = userEvent.setup();
    const deletes: NotificationsDeleteRequest[] = [];
    renderModal(
      makeNotification(
        'notif-announcement-1',
        NotificationKind.ANNOUNCEMENT,
        NotificationState.UNSPECIFIED,
        'Planned maintenance',
      ),
      vi.fn(),
      undefined,
      (request) => deletes.push(request),
      true,
      { role: 'tenant-admin' },
    );

    // The dismiss action is gated on the delete SelfSubjectAccessReview; it
    // appears only after the query resolves allowed.
    await user.click(await screen.findByRole('button', { name: 'Dismiss' }));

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

  it('hides dismiss while the delete review denies it', async () => {
    const { ssarCalls } = renderModal(
      makeNotification(
        'notif-event-1',
        NotificationKind.EVENT,
        NotificationState.UNREAD,
        'Cluster upgrade failed',
      ),
      vi.fn(),
      undefined,
      undefined,
      false,
    );

    await waitFor(() => expect(ssarCalls()).toBe(1));
    expect(screen.queryByRole('button', { name: 'Dismiss' })).not.toBeInTheDocument();
  });
});
