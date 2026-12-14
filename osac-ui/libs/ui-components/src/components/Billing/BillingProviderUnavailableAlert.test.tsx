import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingProviderUnavailableAlert from './BillingProviderUnavailableAlert';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('BillingProviderUnavailableAlert', () => {
  it('warns that account status may be out of date', () => {
    renderWithProviders(<BillingProviderUnavailableAlert />);

    expect(screen.getByText('Billing provider unavailable')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The billing provider did not answer the last check. Account status may be out of date.',
      ),
    ).toBeInTheDocument();
  });
});
