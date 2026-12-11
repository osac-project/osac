import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { BareMetalInstanceCatalogItems, SelfSubjectAccessReviews, ServiceTier } from '@osac/types';

import CatalogCreateDropdown from './CatalogCreateDropdown';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('CatalogCreateDropdown', () => {
  it('keeps BMAAS-only permission errors focusable when create is disabled', async () => {
    const transport = createRouterTransport((router) => {
      router.service(SelfSubjectAccessReviews, {
        create: () => {
          throw new ConnectError('permission check failed', Code.PermissionDenied);
        },
      });
    });
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });

    const { user } = renderWithProviders(
      <CatalogCreateDropdown enabledServices={[ServiceTier.BMAAS]} />,
      {
        transport,
        queryClient,
        session: { role: 'tenant-user' },
        apiFixtures: { enabledServices: [ServiceTier.BMAAS] },
      },
    );

    await waitFor(() => {
      expect(
        queryClient.getQueryState(['permissions', BareMetalInstanceCatalogItems.typeName, 'Create'])
          ?.status,
      ).toBe('error');
    });

    const toggle = screen.getByRole('button', { name: 'Create catalog item' });
    expect(toggle).toBeDisabled();

    await user.tab();

    const tooltip = await screen.findByRole('tooltip');
    expect(document.activeElement).toHaveAttribute('tabindex', '0');
    expect(tooltip).toHaveTextContent(
      /^Failed to check create permissions\s*permission check failed$/,
    );
    expect(document.activeElement).toHaveAccessibleDescription(
      /Failed to check create permissions\s*permission check failed/,
    );
  });
});
