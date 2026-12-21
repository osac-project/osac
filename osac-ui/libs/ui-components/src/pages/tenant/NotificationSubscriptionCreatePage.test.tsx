import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionCreatePage from './NotificationSubscriptionCreatePage';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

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
  it('renders the create-rule wizard', () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Create notification rule' })).toBeInTheDocument();
  });
});
