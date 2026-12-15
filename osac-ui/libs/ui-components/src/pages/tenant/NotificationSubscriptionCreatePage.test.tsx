import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionCreatePage from './NotificationSubscriptionCreatePage';

vi.mock('@osac/ui-components/components/Notification/NotificationSubscriptionWizard', () => ({
  default: () => <div data-testid="subscription-wizard" />,
}));

const renderPage = () =>
  render(
    <TestProviders
      apiFixtures={{ enabledServices: [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS] }}
      session={{ role: 'tenant-admin', tenantId: 'tenant1' }}
    >
      <NotificationSubscriptionCreatePage />
    </TestProviders>,
  );

describe('NotificationSubscriptionCreatePage', () => {
  it('renders the wizard with a breadcrumb back to notifications', () => {
    renderPage();

    expect(screen.getByTestId('subscription-wizard')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Notifications' })).toBeInTheDocument();
  });
});
