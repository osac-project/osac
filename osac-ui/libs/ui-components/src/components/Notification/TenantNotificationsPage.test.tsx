import { Route, Routes, useLocation } from 'react-router-dom';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { NotificationSubscriptions, Notifications, ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import TenantNotificationsPage from './TenantNotificationsPage';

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

const renderPage = (
  role: UserRole,
  options: {
    routerEntries?: string[];
    allowNotificationsCreate?: boolean;
    allowSubscriptionsList?: boolean;
  } = {},
) =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role, tenantId: 'tenant1' }}
      routerEntries={options.routerEntries ?? ['/notifications']}
      transportOverrides={{
        onSelfSubjectAccessReview: (request) => ({
          object: {
            status: {
              allowed:
                request.object?.spec?.service === Notifications.typeName
                  ? (options.allowNotificationsCreate ?? true)
                  : request.object?.spec?.service === NotificationSubscriptions.typeName
                    ? (options.allowSubscriptionsList ?? true)
                    : true,
            },
          },
        }),
      }}
    >
      <TenantNotificationsPage />
    </TestProviders>,
  );

describe('TenantNotificationsPage', () => {
  it('shows the inbox tab by default and switches to subscriptions', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    // The Subscriptions tab renders once the SelfSubjectAccessReview query resolves.
    const subscriptionsTab = await screen.findByRole('tab', { name: 'Subscriptions' });

    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();

    await user.click(subscriptionsTab);

    expect(screen.getByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('deep-links to the subscriptions tab from the URL', async () => {
    renderPage('tenant-admin', { routerEntries: ['/notifications?tab=subscriptions'] });

    expect(await screen.findByTestId('subscriptions-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Subscriptions' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('shows tenant announcements to tenant admins', async () => {
    const user = userEvent.setup();
    renderPage('tenant-admin');

    const announcementsTab = await screen.findByRole('tab', { name: 'Announcements' });
    await user.click(announcementsTab);

    expect(await screen.findByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByTestId('announcements-panel')).toHaveAttribute('data-scope', '1');
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
    expect(
      screen.getByText('Inbox, webhook subscriptions, and announcements for this tenant.'),
    ).toBeInTheDocument();
  });

  it('does not show the Subscriptions or Announcements tabs to tenant users', async () => {
    renderPage('tenant-user', {
      allowNotificationsCreate: false,
      allowSubscriptionsList: false,
    });

    // Wait for the description after both permission queries resolve.
    expect(
      await screen.findByText('Notifications about your workloads and platform activity.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Announcements' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('subscriptions-panel')).not.toBeInTheDocument();
    expect(screen.queryByTestId('announcements-panel')).not.toBeInTheDocument();
  });

  it('falls back to the inbox for a tab the caller cannot open', async () => {
    renderPage('tenant-admin', {
      routerEntries: ['/notifications?tab=announcements'],
      allowNotificationsCreate: false,
    });

    expect(
      await screen.findByText('Inbox and webhook subscriptions for this tenant.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByRole('tab', { name: 'Announcements' })).not.toBeInTheDocument();
  });

  it('deep-links to the announcements tab from the URL', async () => {
    renderPage('tenant-admin', { routerEntries: ['/notifications?tab=announcements'] });

    expect(await screen.findByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Announcements' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('still deep-links through the legacy announcements tab param', async () => {
    renderPage('tenant-admin', { routerEntries: ['/notifications?tab=announcements'] });

    expect(await screen.findByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Announcements' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('redirects the platform admin to the provider console', async () => {
    render(
      <TestProviders
        session={{ role: 'admin', tenantId: 'tenant1' }}
        routerEntries={['/notifications']}
      >
        <Routes>
          <Route path="/notifications" element={<TenantNotificationsPage />} />
          <Route path="/admin/notifications" element={<div data-testid="provider-console" />} />
        </Routes>
      </TestProviders>,
    );

    // The bell's SSAR registers /notifications for the platform admin too, but
    // the tenant console is not their page: the route lands on the provider one.
    expect(await screen.findByTestId('provider-console')).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Inbox' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Announcements' })).not.toBeInTheDocument();
  });

  it('carries the query string across the admin redirect', async () => {
    const ProviderConsole = () => {
      const loc = useLocation();
      return <div data-testid="provider-console">{loc.search}</div>;
    };
    render(
      <TestProviders
        session={{ role: 'admin', tenantId: 'tenant1' }}
        routerEntries={['/notifications?tab=announcements']}
      >
        <Routes>
          <Route path="/notifications" element={<TenantNotificationsPage />} />
          <Route path="/admin/notifications" element={<ProviderConsole />} />
        </Routes>
      </TestProviders>,
    );

    // The deep-linked tab param survives: no silent Inbox fallback.
    expect(await screen.findByTestId('provider-console')).toHaveTextContent('tab=announcements');
  });
});
