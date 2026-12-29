import { Code, ConnectError } from '@connectrpc/connect';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { NotificationKind, NotificationScope, type NotificationsCreateRequest } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import SendAnnouncementDialog from './SendAnnouncementDialog';

const renderDialog = (
  scope: NotificationScope,
  onCreate?: (request: NotificationsCreateRequest) => void,
  createError?: Error,
) =>
  render(
    <TestProviders
      session={{ role: scope === NotificationScope.PLATFORM ? 'admin' : 'tenant-admin' }}
      transportOverrides={{
        onNotificationCreate: (request) => {
          onCreate?.(request);
          if (createError) {
            return Promise.reject(createError);
          }
          return { object: request.object };
        },
      }}
    >
      <SendAnnouncementDialog scope={scope} onClose={vi.fn()} />
    </TestProviders>,
  );

const fillAnnouncement = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.type(screen.getByRole('textbox', { name: 'Title' }), '  Maintenance window  ');
  await user.type(
    screen.getByRole('textbox', { name: 'Message' }),
    '  Control plane upgrade on Sunday.  ',
  );
};

describe('SendAnnouncementDialog', () => {
  it('creates one shared platform announcement', async () => {
    const user = userEvent.setup();
    const requests: NotificationsCreateRequest[] = [];
    renderDialog(NotificationScope.PLATFORM, (request) => requests.push(request));

    await fillAnnouncement(user);
    await user.click(screen.getByRole('button', { name: 'Announcement to all tenants' }));

    await waitFor(() => expect(requests).toHaveLength(1));
    const object = requests[0].object;
    expect(object?.spec?.kind).toBe(NotificationKind.ANNOUNCEMENT);
    expect(object?.spec?.scope).toBe(NotificationScope.PLATFORM);
    expect(object?.spec?.title).toBe('Maintenance window');
    expect(object?.spec?.description).toBe('Control plane upgrade on Sunday.');
  });

  it('creates a tenant-scope announcement for tenant admins', async () => {
    const user = userEvent.setup();
    const requests: NotificationsCreateRequest[] = [];
    renderDialog(NotificationScope.TENANT, (request) => requests.push(request));

    await fillAnnouncement(user);
    await user.click(screen.getByRole('button', { name: 'Announcement' }));

    await waitFor(() => expect(requests).toHaveLength(1));
    expect(requests[0].object?.spec?.scope).toBe(NotificationScope.TENANT);
  });

  it('requires a title', async () => {
    const user = userEvent.setup();
    renderDialog(NotificationScope.PLATFORM);

    await user.click(screen.getByRole('button', { name: 'Announcement to all tenants' }));

    expect(await screen.findByText('Title is required')).toBeInTheDocument();
    expect(screen.queryByText('Message is required')).not.toBeInTheDocument();
  });

  it('shows the description hint as a placeholder, not helper text', () => {
    renderDialog(NotificationScope.PLATFORM);

    const message = screen.getByRole('textbox', { name: 'Message' });
    expect(message).toHaveAttribute(
      'placeholder',
      'Describe impact, window, and any required tenant action.',
    );
    expect(
      screen.queryByText('Describe impact, window, and any required tenant action.'),
    ).not.toBeInTheDocument();
  });

  it('shows server errors and keeps the dialog open', async () => {
    const user = userEvent.setup();
    renderDialog(
      NotificationScope.PLATFORM,
      undefined,
      new ConnectError('announcement denied', Code.PermissionDenied),
    );

    await fillAnnouncement(user);
    await user.click(screen.getByRole('button', { name: 'Announcement to all tenants' }));

    expect(await screen.findByText('Failed to send the announcement')).toBeInTheDocument();
    expect(screen.getByText('announcement denied')).toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: 'Send announcement' })).toBeInTheDocument();
  });
});
