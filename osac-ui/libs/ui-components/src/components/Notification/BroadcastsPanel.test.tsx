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
  type NotificationsDeleteRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import BroadcastsPanel from './BroadcastsPanel';

const makeBroadcast = (
  id: string,
  scope: NotificationScope,
  title: string,
  tenant: string,
  seconds: bigint,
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
      title,
      description: `${title} description`,
    },
  });

const platformBroadcast = makeBroadcast(
  'notification-platform',
  NotificationScope.PLATFORM,
  'Platform maintenance',
  'osac-system',
  1_700_000_000n,
);

const tenantBroadcast = makeBroadcast(
  'notification-tenant',
  NotificationScope.TENANT,
  'Tenant maintenance',
  'tenant-1',
  1_700_000_100n,
);
const foreignTenantBroadcast = makeBroadcast(
  'notification-tenant-2',
  NotificationScope.TENANT,
  'Other tenant maintenance',
  'tenant-2',
  1_700_000_200n,
);

const renderPanel = (
  notifications: Notification[],
  role: 'admin' | 'tenant-admin',
  onDelete?: (request: NotificationsDeleteRequest) => void,
) =>
  render(
    <TestProviders
      apiFixtures={{ notifications }}
      session={{ role, tenantId: 'tenant-1' }}
      transportOverrides={{
        onNotificationDelete: (request) => {
          onDelete?.(request);
          return {};
        },
      }}
    >
      <BroadcastsPanel
        scope={role === 'admin' ? NotificationScope.PLATFORM : NotificationScope.TENANT}
      />
    </TestProviders>,
  );

describe('BroadcastsPanel', () => {
  it('shows platform and tenant broadcasts with tenant identity to provider admins', async () => {
    renderPanel([platformBroadcast, tenantBroadcast], 'admin');

    expect(await screen.findByText('Platform maintenance')).toBeInTheDocument();
    expect(screen.getByText('Tenant maintenance')).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Tenant' })).toBeInTheDocument();
    expect(screen.getByText('All tenants')).toBeInTheDocument();
    expect(screen.getByText('tenant-1')).toBeInTheDocument();
  });

  it('only offers provider-admin deletion for platform-scope broadcasts', async () => {
    const user = userEvent.setup();
    const deleted: NotificationsDeleteRequest[] = [];
    renderPanel([platformBroadcast, tenantBroadcast], 'admin', (request) => deleted.push(request));

    expect(
      await screen.findByRole('button', { name: 'Actions for Platform maintenance' }),
    ).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Actions for Tenant maintenance' }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Actions for Platform maintenance' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    await waitFor(() => expect(deleted).toHaveLength(1));
    expect(deleted[0].id).toBe('notification-platform');
  });

  it('shows tenant admins only their tenant-scope broadcasts', async () => {
    const user = userEvent.setup();
    const deleted: NotificationsDeleteRequest[] = [];
    renderPanel([platformBroadcast, tenantBroadcast], 'tenant-admin', (request) =>
      deleted.push(request),
    );

    expect(await screen.findByText('Tenant maintenance')).toBeInTheDocument();
    expect(screen.queryByText('Platform maintenance')).not.toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Tenant' })).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Actions for Tenant maintenance' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    await waitFor(() => expect(deleted).toHaveLength(1));
    expect(deleted[0].id).toBe('notification-tenant');
  });

  it('offers no dismissal for another tenant’s broadcast', async () => {
    const user = userEvent.setup();
    const deleted: NotificationsDeleteRequest[] = [];
    renderPanel([tenantBroadcast, foreignTenantBroadcast], 'tenant-admin', (request) =>
      deleted.push(request),
    );

    // The server never returns another tenant's rows (see it_notifications_tenant_isolation_test.go);
    // the mock transport does not model caller visibility, so this row leaking in is a test artifact.
    // The UI must still not offer a dismiss action for a row whose tenant is not the caller's.
    expect(await screen.findByText('Other tenant maintenance')).toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Actions for Other tenant maintenance' }),
    ).not.toBeInTheDocument();
    expect(deleted).toHaveLength(0);
    await user.click(screen.getByRole('button', { name: 'Actions for Tenant maintenance' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));
    await waitFor(() => expect(deleted).toHaveLength(1));
    expect(deleted[0].id).toBe('notification-tenant');
  });

  it('uses server pagination and ordering', async () => {
    const user = userEvent.setup();
    const broadcasts = Array.from({ length: 11 }, (_, index) =>
      makeBroadcast(
        `notification-${index + 1}`,
        NotificationScope.PLATFORM,
        `Broadcast ${String(index + 1).padStart(2, '0')}`,
        'osac-system',
        1_700_000_000n - BigInt(index),
      ),
    );
    renderPanel(broadcasts, 'admin');

    expect(await screen.findByText('Broadcast 01')).toBeInTheDocument();
    expect(screen.getByText('Broadcast 10')).toBeInTheDocument();
    expect(screen.queryByText('Broadcast 11')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Go to next page' }));

    expect(await screen.findByText('Broadcast 11')).toBeInTheDocument();
    expect(screen.queryByText('Broadcast 01')).not.toBeInTheDocument();
  });

  it('shows the empty state', async () => {
    renderPanel([], 'admin');

    expect(await screen.findByText('No broadcasts yet')).toBeInTheDocument();
  });
});
