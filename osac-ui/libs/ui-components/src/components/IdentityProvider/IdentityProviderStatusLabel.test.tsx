import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { IdentityProviderPhase, type IdentityProvider } from '@osac/types';

import IdentityProviderStatusLabel from './IdentityProviderStatusLabel';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('IdentityProviderStatusLabel', () => {
  it('shows the error message in a tooltip for an error status', async () => {
    const idp = {
      status: {
        phase: IdentityProviderPhase.ERROR,
        message: 'The authorization URL is malformed.',
      },
    } as IdentityProvider;
    renderWithProviders(<IdentityProviderStatusLabel idp={idp} />);

    const trigger = screen.getByText('Error').closest('[tabindex="0"]');
    expect(trigger).not.toBeNull();
    trigger?.focus();

    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'The authorization URL is malformed.',
    );
  });
});
