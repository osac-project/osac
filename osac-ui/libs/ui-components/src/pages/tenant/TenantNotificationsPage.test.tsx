import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import TenantNotificationsPage from './TenantNotificationsPage';

vi.mock('@osac/ui-components/components/Notification/inbox/InboxTable', () => ({
  default: () => <div data-testid="inbox-table" />,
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
  it('renders the inbox for tenant admins', () => {
    renderPage('tenant-admin');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
  });

  it('renders the inbox for tenant users', () => {
    renderPage('tenant-user');
    expect(screen.getByTestId('inbox-table')).toBeInTheDocument();
  });
});
