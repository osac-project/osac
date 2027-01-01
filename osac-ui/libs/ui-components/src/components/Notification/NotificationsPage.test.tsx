import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationsPage from './NotificationsPage';

vi.mock('@osac/ui-components/components/Notification/inbox/InboxTable', () => ({
  default: () => <div data-testid="inbox-table" />,
}));

vi.mock('@osac/ui-components/components/Notification/NotificationSubscriptionsPanel', () => ({
  default: () => <div data-testid="subscriptions-panel" />,
}));

vi.mock('@osac/ui-components/components/Notification/AnnouncementsPanel', () => ({
  default: ({ scope }: { scope: number }) => (
    <div data-testid="announcements-panel" data-scope={String(scope)} />
  ),
}));

// The panels are mocked below, so the tab's list check is the only SSAR the
// page test issues; denying every review denies exactly that check.
const denyAccess: MockTransportOverrides = {
  onSelfSubjectAccessReview: () => ({ object: { status: { allowed: false } } }),
};

const renderPage = (
  role: UserRole,
  routerEntries: string[] = ['/notifications'],
  transportOverrides: MockTransportOverrides = {},
) =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role, tenantId: 'tenant1' }}
      routerEntries={routerEntries}
      transportOverrides={transportOverrides}
    >
      <NotificationsPage />
    </TestProviders>,
  );

describe('NotificationsPage', () => {
  it.each(['tenant-admin', 'tenant-user', 'admin'] as const)(
    'shows the inbox to %s by default',
    (role) => {
      renderPage(role);

      expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
      expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    },
  );

  it('hides the subscriptions tab when the list check denies', () => {
    renderPage('tenant-user', ['/notifications'], denyAccess);

    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
  });

  it('shows subscriptions and tenant-scoped announcements to tenant admins', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    expect(await screen.findByRole('tab', { name: 'Subscriptions' })).toBeInTheDocument();
    await user.click(screen.getByRole('tab', { name: 'Announcements' }));

    expect(screen.getByTestId('announcements-panel')).toHaveAttribute('data-scope', '1');
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('shows subscriptions and platform-scoped announcements to the provider admin', async () => {
    const user = userEvent.setup();
    renderPage('admin');

    expect(await screen.findByRole('tab', { name: 'Subscriptions' })).toBeInTheDocument();
    await user.click(screen.getByRole('tab', { name: 'Announcements' }));

    expect(screen.getByTestId('announcements-panel')).toHaveAttribute('data-scope', '2');
  });

  it('hides announcements from tenant users', () => {
    renderPage('tenant-user');

    expect(screen.queryByRole('tab', { name: 'Announcements' })).not.toBeInTheDocument();
  });

  it('deep-links to the announcements tab for the provider admin', () => {
    renderPage('admin', ['/notifications?tab=announcements']);

    expect(screen.getByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Announcements' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('deep-links to the subscriptions tab when the list check grants', async () => {
    renderPage('tenant-admin', ['/notifications?tab=subscriptions']);

    expect(await screen.findByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Subscriptions' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('falls back to the inbox when the list check denies a subscriptions deep link', () => {
    renderPage('tenant-user', ['/notifications?tab=subscriptions'], denyAccess);

    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
  });

  it('falls back to the inbox for a tab the role cannot open', () => {
    renderPage('tenant-user', ['/notifications?tab=announcements']);

    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
  });
});
