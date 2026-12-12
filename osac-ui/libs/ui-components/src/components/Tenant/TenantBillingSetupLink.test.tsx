import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { TenantSchema } from '@osac/types/private';

import TenantBillingSetupLink from './TenantBillingSetupLink';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('TenantBillingSetupLink', () => {
  it('links to the billing step of the tenant edit wizard', () => {
    const tenant = create(TenantSchema, { id: 'tenant-a', metadata: { name: 'tenant-a' } });
    renderWithProviders(<TenantBillingSetupLink tenant={tenant} />);

    expect(screen.getByRole('link', { name: 'Billing pending' })).toHaveAttribute(
      'href',
      '/admin/tenants/tenant-a/edit?step=billing',
    );
  });
});
