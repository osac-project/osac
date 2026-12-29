import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import {
  type Notification,
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  type NotificationsCreateRequest,
  type NotificationsDeleteRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import AnnouncementsPanel from './AnnouncementsPanel';

const makeAnnouncement = (
  id: string,
  scope: NotificationScope,
  title: string,
  tenant: string,
  seconds: bigint,
  recipientId = '',
): Notification =>
  create(NotificationSchema, {
    id,
    metadata: {
      name: id,
      tenant,
      creationTimestamp: create(TimestampSchema, { seconds }),
    },
    spec: {
      kind: NotificationKind.ANNOUNCEMENT,
      severity: NotificationSeverity.WARNING,
      type: 'osac.notification.announcement.broadcast',
      scope,
      // Masters carry an empty recipient; per-user copies must not list here.
      recipientId,
      title,
      description: `${title} description`,
    },
  });

const platformAnnouncement = makeAnnouncement(
  'notification-platform',
  NotificationScope.PLATFORM,
  'Platform maintenance',
  'osac-system',
  1_700_000_000n,
);

const tenantAnnouncement = makeAnnouncement(
  'notification-tenant',
  NotificationScope.TENANT,
  'Tenant maintenance',
  'tenant-1',
  1_700_000_100n,
);

interface RenderPanelOptions {
  scope: NotificationScope;
  role: 'admin' | 'tenant-admin';
  notifications: Notification[];
  onDelete?: (request: NotificationsDeleteRequest) => void;
  onCreate?: (request: NotificationsCreateRequest) => void;
  allowDelete?: boolean;
  routerEntries?: string[];
}

const renderPanel = ({
  scope,
  role,
  notifications,
  onDelete,
  onCreate,
  allowDelete = true,
  routerEntries = ['/'],
}: RenderPanelOptions) =>
  render(
    <TestProviders
      apiFixtures={{ notifications }}
      session={{ role, tenantId: 'tenant-1' }}
      routerEntries={routerEntries}
      transportOverrides={{
        onNotificationDelete: (request) => {
          onDelete?.(request);
          return {};
        },
        onNotificationCreate: (request) => {
          onCreate?.(request);
          return { object: request.object };
        },
        onSelfSubjectAccessReview: (request) => ({
          object: {
            status: {
              allowed: request.object?.spec?.method === 'Delete' ? allowDelete : true,
            },
          },
        }),
      }}
    >
      <AnnouncementsPanel scope={scope} />
    </TestProviders>,
  );

describe('AnnouncementsPanel', () => {
  it('lists only platform-wide masters to provider admins, with no tenant column', async () => {
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: [platformAnnouncement, tenantAnnouncement],
    });

    expect(await screen.findByText('Platform maintenance')).toBeInTheDocument();
    // Long titles and messages wrap and clamp through the shared TruncatedText
    // instead of stretching the table sideways.
    // Tenant-internal announcements never reach the CSP list.
    expect(screen.queryByText('Tenant maintenance')).not.toBeInTheDocument();
    expect(screen.queryByText('tenant-1')).not.toBeInTheDocument();
    // Every row is platform-wide, so the tenant column is gone entirely.
    expect(screen.queryByRole('columnheader', { name: 'Tenant' })).not.toBeInTheDocument();
  });

  it('lists only master announcements, never per-user copies', async () => {
    const announcementCopy = makeAnnouncement(
      'notification-copy',
      NotificationScope.PLATFORM,
      'Platform maintenance copy',
      'osac-system',
      1_700_000_050n,
      'test-user',
    );
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: [platformAnnouncement, announcementCopy],
    });

    expect(await screen.findByText('Platform maintenance')).toBeInTheDocument();
    // The admin's own copy of the announcement is a personal row; only the
    // master belongs on the management list.
    expect(screen.queryByText('Platform maintenance copy')).not.toBeInTheDocument();
  });

  it('shows tenant admins only their tenant-scope announcements', async () => {
    renderPanel({
      scope: NotificationScope.TENANT,
      role: 'tenant-admin',
      notifications: [platformAnnouncement, tenantAnnouncement],
    });

    expect(await screen.findByText('Tenant maintenance')).toBeInTheDocument();
    expect(screen.queryByText('Platform maintenance')).not.toBeInTheDocument();
  });

  it('deletes an announcement through the confirm that removes the master from every console', async () => {
    const user = userEvent.setup();
    const deleted: NotificationsDeleteRequest[] = [];
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: [platformAnnouncement],
      onDelete: (request) => deleted.push(request),
    });

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Platform maintenance' }),
    );
    // The master's action names its blast radius: it retracts the announcement
    // from every console, unlike a per-row Delete which removes one row.
    const deleteAction = await screen.findByRole('menuitem', { name: 'Delete announcement' });
    // The master's action is a normal menu item, not a red destructive one.
    expect(deleteAction.closest('li')).not.toHaveClass('pf-m-danger');
    expect(screen.queryByRole('menuitem', { name: 'Delete' })).not.toBeInTheDocument();

    await user.click(deleteAction);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getAllByText('Delete Platform maintenance?').length).toBeGreaterThan(0);
    expect(
      within(dialog).getByText(
        'The announcement will be removed and can no longer be seen in consoles.',
      ),
    ).toBeInTheDocument();
    const confirm = within(dialog).getByRole('button', { name: 'Delete' });
    expect(confirm).toHaveClass('pf-m-danger');

    await user.click(confirm);

    await waitFor(() => expect(deleted).toHaveLength(1));
    expect(deleted[0].id).toBe('notification-platform');
  });

  it('shows the deleted announcement toast', async () => {
    const user = userEvent.setup();
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: [platformAnnouncement],
    });

    await user.click(
      await screen.findByRole('button', { name: 'Actions for Platform maintenance' }),
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Delete announcement' }));
    await user.click(await screen.findByRole('button', { name: 'Delete' }));

    expect(await screen.findByText('Announcement deleted')).toBeInTheDocument();
  });

  it('hides the delete action when the caller cannot delete notifications', async () => {
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: [platformAnnouncement],
      allowDelete: false,
    });

    // The row renders once the delete-permission query resolves; without the
    // permission there is no action menu to open at all.
    expect(await screen.findByText('Platform maintenance')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Actions for Platform maintenance' })).toBeNull();
  });

  it('sends a announcement from the create-gated button', async () => {
    const user = userEvent.setup();
    const created: NotificationsCreateRequest[] = [];
    renderPanel({
      scope: NotificationScope.TENANT,
      role: 'tenant-admin',
      notifications: [],
      onCreate: (request) => created.push(request),
    });

    await user.click(await screen.findByRole('button', { name: 'Send announcement' }));
    await user.type(screen.getByRole('textbox', { name: 'Title' }), 'Maintenance window');
    await user.click(screen.getByRole('button', { name: 'Announcement' }));

    await waitFor(() => expect(created).toHaveLength(1));
    expect(created[0].object?.spec?.scope).toBe(NotificationScope.TENANT);
    expect(created[0].object?.spec?.title).toBe('Maintenance window');
  });

  it('lists every master without pagination controls', async () => {
    const many = Array.from({ length: 7 }, (_, index) =>
      makeAnnouncement(
        `announcement-${index}`,
        NotificationScope.PLATFORM,
        `Announcement ${index}`,
        'osac-system',
        BigInt(1_700_000_000 + index),
      ),
    );
    renderPanel({
      scope: NotificationScope.PLATFORM,
      role: 'admin',
      notifications: many,
    });

    for (const index of [6, 3, 0]) {
      expect(await screen.findByText(`Announcement ${index}`)).toBeInTheDocument();
    }
    expect(screen.queryByRole('button', { name: 'Go to next page' })).toBeNull();
  });
});
