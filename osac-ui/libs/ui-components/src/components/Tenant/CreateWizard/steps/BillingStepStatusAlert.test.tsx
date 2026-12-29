import { render, screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import BillingStepStatusAlert from './BillingStepStatusAlert';

describe('BillingStepStatusAlert', () => {
  it.each<['unavailable' | 'permission-denied' | 'status-error', string, string]>([
    [
      'unavailable',
      'Billing provider unavailable',
      'The billing provider is unavailable. You can register without billing and set it up later.',
    ],
    [
      'permission-denied',
      'Permission denied',
      'You do not have permission to check billing setup. You can register without billing and set it up later.',
    ],
    [
      'status-error',
      'Billing setup could not be checked',
      'Billing setup could not be checked. You can register without billing and set it up later.',
    ],
  ])('shows the %s title and explanation', (mode, title, body) => {
    render(<BillingStepStatusAlert mode={mode} />);

    expect(screen.getByText(title)).toBeInTheDocument();
    expect(screen.getByText(body)).toBeInTheDocument();
    expect(screen.getByText(title).closest('.pf-v6-c-alert')).toHaveAttribute(
      'aria-live',
      'polite',
    );
  });
});
