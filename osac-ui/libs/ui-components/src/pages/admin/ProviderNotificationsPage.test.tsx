import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import ProviderNotificationsPage from './ProviderNotificationsPage';

vi.mock('@osac/ui-components/components/Notification/InboxTable', () => ({
  default: () => <div data-testid="inbox-table" />,
}));

vi.mock('@osac/ui-components/components/Notification/BroadcastsPanel', () => ({
  default: () => <div data-testid="broadcasts-panel" />,
}));

const renderPage = () =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role: 'admin', tenantId: 'tenant1' }}
    >
      <ProviderNotificationsPage />
    </TestProviders>,
  );

describe('ProviderNotificationsPage', () => {
  it('shows the inbox tab by default and switches to broadcasts', async () => {
    const user = userEvent.setup();
    renderPage();

    expect(screen.getByRole('tab', { name: 'Inbox' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
    expect(screen.queryByTestId('broadcasts-panel')).not.toBeInTheDocument();

    await user.click(screen.getByRole('tab', { name: 'Broadcasts' }));

    expect(screen.getByTestId('broadcasts-panel')).toBeInTheDocument();
    expect(screen.queryByTestId('inbox-table')).not.toBeInTheDocument();
  });

  it('does not offer a Preferences tab', () => {
    renderPage();

    expect(screen.queryByRole('tab', { name: 'Preferences' })).not.toBeInTheDocument();
  });
});
