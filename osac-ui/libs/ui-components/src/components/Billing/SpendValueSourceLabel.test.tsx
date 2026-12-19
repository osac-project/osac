import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import SpendValueSourceLabel from './SpendValueSourceLabel';
import { renderWithProviders } from '../../test-utils/TestProviders';

describe('SpendValueSourceLabel', () => {
  it('labels provider-reported values', () => {
    renderWithProviders(<SpendValueSourceLabel source="provider" />);

    expect(screen.getByText('Provider')).toBeInTheDocument();
  });

  it('labels OSAC-derived values', () => {
    renderWithProviders(<SpendValueSourceLabel source="derived" />);

    expect(screen.getByText('Derived')).toBeInTheDocument();
  });
});
