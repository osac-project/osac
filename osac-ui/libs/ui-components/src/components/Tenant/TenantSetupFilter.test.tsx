import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import TenantSetupFilter from './TenantSetupFilter';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('TenantSetupFilter', () => {
  it('summarises an empty selection as all setup states', () => {
    renderWithProviders(
      <TenantSetupFilter
        setupFilters={[]}
        onToggle={vi.fn()}
        onClear={vi.fn()}
        showBillingOption
        isBillingOptionDisabled={false}
      />,
    );

    expect(screen.getByRole('button', { name: 'All setup states' })).toBeInTheDocument();
  });

  it('lists the selected setup states in the toggle label', () => {
    renderWithProviders(
      <TenantSetupFilter
        setupFilters={['ready', 'needs-billing']}
        onToggle={vi.fn()}
        onClear={vi.fn()}
        showBillingOption
        isBillingOptionDisabled={false}
      />,
    );

    expect(
      screen.getByRole('button', { name: 'Ready for provisioning, Needs billing setup' }),
    ).toBeInTheDocument();
  });

  it('reports the selected setup state to its caller', async () => {
    const onToggle = vi.fn();
    const { user } = renderWithProviders(
      <TenantSetupFilter
        setupFilters={[]}
        onToggle={onToggle}
        onClear={vi.fn()}
        showBillingOption
        isBillingOptionDisabled={false}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'All setup states' }));
    await user.click(screen.getByRole('checkbox', { name: /Needs billing setup/ }));

    expect(onToggle).toHaveBeenCalledWith('needs-billing');
  });

  it('hides the billing option when billing is not configured', async () => {
    const { user } = renderWithProviders(
      <TenantSetupFilter
        setupFilters={[]}
        onToggle={vi.fn()}
        onClear={vi.fn()}
        showBillingOption={false}
        isBillingOptionDisabled={false}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'All setup states' }));

    expect(screen.getByRole('checkbox', { name: /Ready for provisioning/ })).toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: /Needs billing setup/ })).not.toBeInTheDocument();
  });

  it('disables the billing option while billing setup is still loading', async () => {
    const { user } = renderWithProviders(
      <TenantSetupFilter
        setupFilters={[]}
        onToggle={vi.fn()}
        onClear={vi.fn()}
        showBillingOption
        isBillingOptionDisabled
      />,
    );

    await user.click(screen.getByRole('button', { name: 'All setup states' }));

    expect(screen.getByRole('checkbox', { name: /Needs billing setup/ })).toBeDisabled();
  });
});
