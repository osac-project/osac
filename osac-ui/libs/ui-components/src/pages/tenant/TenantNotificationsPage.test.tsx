import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import TenantNotificationsPage from './TenantNotificationsPage';

vi.mock('@osac/ui-components/components/Notification/InboxTable', () => ({
  default: () => <div data-testid="inbox-table" />,
}));

vi.mock('@osac/ui-components/components/Notification/NotificationSubscriptionsPanel', () => ({
  default: ({ readOnly }: { readOnly?: boolean }) => (
    <div data-testid="subscriptions-panel" data-readonly={String(readOnly ?? false)} />
  ),
}));

vi.mock('@osac/ui-components/components/Notification/BroadcastsPanel', () => ({
  default: ({ scope }: { scope: number }) => (
    <div data-testid="broadcasts-panel" data-scope={String(scope)} />
  ),
}));

const renderPage = (role: UserRole) =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role, tenantId: 'tenant1' }}
    >
      <TenantNotificationsPage />
    </TestProviders>,
  );

describe('TenantNotificationsPage', () => {
  it('shows the inbox tab by default and switches to rules', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();

    await user.click(screen.getByRole('tab', { name: 'Rules' }));

    expect(screen.getByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('passes readOnly={false} to the rules panel for tenant-admin', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    await user.click(screen.getByRole('tab', { name: 'Rules' }));

    expect(screen.getByTestId('subscriptions-panel')).toHaveAttribute('data-readonly', 'false');
  });

  it('shows tenant broadcasts to tenant admins', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    await user.click(screen.getByRole('tab', { name: 'Broadcasts' }));

    expect(screen.getByTestId('broadcasts-panel')).toBeInTheDocument();
    expect(screen.getByTestId('broadcasts-panel')).toHaveAttribute('data-scope', '1');
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('does not show the Rules or Broadcasts tabs to tenant users', () => {
    renderPage('tenant-user');

    expect(screen.getByRole('tab', { name: 'Inbox' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Rules' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Broadcasts' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('subscriptions-panel')).not.toBeInTheDocument();
    expect(screen.queryByTestId('broadcasts-panel')).not.toBeInTheDocument();
  });
});
