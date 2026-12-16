import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import NetworkingResourceOriginBadge from './NetworkingResourceOriginBadge';

describe('NetworkingResourceOriginBadge', () => {
  it('renders a plain gray label for a tenant default', () => {
    render(<NetworkingResourceOriginBadge origin="default" />);

    const label = screen.getByText('System managed');
    expect(label.tagName).toBe('SPAN');
    expect(label).toHaveClass('pf-v6-u-color-200');
  });

  it('renders the Auto label for an auto-created resource', () => {
    render(<NetworkingResourceOriginBadge origin="auto" />);

    expect(screen.getByText('Auto')).toBeInTheDocument();
  });

  it('explains the tenant default in a tooltip', async () => {
    const user = userEvent.setup();
    render(<NetworkingResourceOriginBadge origin="default" />);

    await user.hover(screen.getByText('System managed'));

    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Created by OSAC as the tenant default.',
    );
  });

  it('explains an auto-created resource in a tooltip', async () => {
    const user = userEvent.setup();
    render(<NetworkingResourceOriginBadge origin="auto" />);

    await user.hover(screen.getByText('Auto'));

    expect(await screen.findByRole('tooltip')).toHaveTextContent('Created automatically by OSAC.');
  });
});
