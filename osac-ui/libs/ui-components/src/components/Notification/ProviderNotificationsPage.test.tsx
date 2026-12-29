import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { Notifications, ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import ProviderNotificationsPage from './ProviderNotificationsPage';

vi.mock('@osac/ui-components/components/Notification/inbox/InboxTable', () => ({
  default: () => <div data-testid="inbox-table" />,
}));

vi.mock('@osac/ui-components/components/Notification/AnnouncementsPanel', () => ({
  default: () => <div data-testid="announcements-panel" />,
}));

const renderPage = (allowCreate = true, routerEntries: string[] = ['/']) =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role: 'admin', tenantId: 'tenant-1' }}
      routerEntries={routerEntries}
      transportOverrides={{
        onSelfSubjectAccessReview: (request) => ({
          object: {
            status: {
              allowed: request.object?.spec?.service !== Notifications.typeName || allowCreate,
            },
          },
        }),
      }}
    >
      <ProviderNotificationsPage />
    </TestProviders>,
  );

describe('ProviderNotificationsPage', () => {
  it('shows the inbox tab by default and switches to announcements', async () => {
    const user = userEvent.setup();
    renderPage();

    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
    expect(screen.queryByTestId('announcements-panel')).not.toBeInTheDocument();

    await user.click(await screen.findByRole('tab', { name: 'Announcements' }));

    expect(screen.getByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('deep-links to the announcements tab from the URL', async () => {
    renderPage(true, ['/admin/notifications?tab=announcements']);

    expect(await screen.findByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Announcements' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('still deep-links through the legacy announcements tab param', async () => {
    renderPage(true, ['/admin/notifications?tab=announcements']);

    expect(await screen.findByTestId('announcements-panel')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Announcements' })).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('does not offer a Subscriptions tab', () => {
    renderPage();

    expect(screen.queryByRole('tab', { name: 'Subscriptions' })).not.toBeInTheDocument();
  });

  it('hides the Announcements tab and its mention without create permission', async () => {
    renderPage(false);

    // Wait for the permission query to resolve before asserting absence.
    expect(await screen.findByText('Review platform notifications.')).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: 'Announcements' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('announcements-panel')).not.toBeInTheDocument();
  });
});
