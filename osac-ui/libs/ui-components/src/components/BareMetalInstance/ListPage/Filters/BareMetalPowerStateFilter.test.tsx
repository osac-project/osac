import { screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import BareMetalPowerStateFilter from './BareMetalPowerStateFilter';
import { renderWithProviders } from '../../../../test-utils/TestProviders';

describe('BareMetalPowerStateFilter', () => {
  it('calls onTogglePowerState when a power state is selected', async () => {
    const onTogglePowerState = vi.fn();
    const { user } = renderWithProviders(
      <BareMetalPowerStateFilter
        selected={[]}
        onTogglePowerState={onTogglePowerState}
        onClearPowerStates={vi.fn()}
      />,
    );

    await user.click(screen.getByRole('button', { name: 'Power state' }));
    await user.click(screen.getByRole('checkbox', { name: 'Running' }));

    expect(onTogglePowerState).toHaveBeenCalledWith('running');
  });

  it('calls onTogglePowerState when a selected power state is toggled off', async () => {
    const onTogglePowerState = vi.fn();
    const { user } = renderWithProviders(
      <BareMetalPowerStateFilter
        selected={['running']}
        onTogglePowerState={onTogglePowerState}
        onClearPowerStates={vi.fn()}
      />,
    );

    await user.click(screen.getByRole('button', { name: /^Power state/ }));
    await user.click(screen.getByRole('checkbox', { name: 'Running' }));

    expect(onTogglePowerState).toHaveBeenCalledWith('running');
  });
});
