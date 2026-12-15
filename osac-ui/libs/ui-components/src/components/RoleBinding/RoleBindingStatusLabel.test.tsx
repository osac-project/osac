import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type RoleBinding, RoleBindingState } from '@osac/types';

import RoleBindingStatusLabel from './RoleBindingStatusLabel';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('RoleBindingStatusLabel', () => {
  it('shows the error message in a tooltip for a failed status', async () => {
    const rb = {
      status: {
        state: RoleBindingState.FAILED,
        message: 'The user does not satisfy the role binding requirements.',
      },
    } as RoleBinding;
    renderWithProviders(<RoleBindingStatusLabel rb={rb} />);

    const trigger = screen.getByText('Failed').closest<HTMLElement>('[tabindex="0"]');
    expect(trigger).not.toBeNull();
    trigger?.focus();

    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'The user does not satisfy the role binding requirements.',
    );
  });
});
