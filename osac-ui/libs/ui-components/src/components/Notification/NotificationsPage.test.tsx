import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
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

const renderPage = (role: UserRole, routerEntries: string[] = ['/notifications']) =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role, tenantId: 'tenant1' }}
      routerEntries={routerEntries}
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

  it('shows subscriptions to tenant users', async () => {
    const user = userEvent.setup();
    renderPage('tenant-user');

    await user.click(screen.getByRole('tab', { name: 'Subscriptions' }));

    expect(screen.getByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('shows subscriptions and tenant-scoped announcements to tenant admins', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    expect(screen.getByRole('tab', { name: 'Subscriptions' })).toBeInTheDocument();
    await user.click(screen.getByRole('tab', { name: 'Announcements' }));

    expect(screen.getByTestId('announcements-panel')).toHaveAttribute('data-scope', '1');
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('shows platform-scoped announcements to the provider admin and no subscriptions', async () => {
    const user = userEvent.setup();
    renderPage('admin');

    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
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

  it('deep-links to the subscriptions tab for tenant users', () => {
    renderPage('tenant-user', ['/notifications?tab=subscriptions']);

    expect(screen.getByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Subscriptions' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('falls back to the inbox for a tab the role cannot open', () => {
    renderPage('tenant-user', ['/notifications?tab=announcements']);

    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
  });
});
