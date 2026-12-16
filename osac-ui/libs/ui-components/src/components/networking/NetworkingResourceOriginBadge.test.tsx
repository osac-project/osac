import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import NetworkingResourceOriginBadge from './NetworkingResourceOriginBadge';
import { renderWithProviders } from '../../test-utils/TestProviders';

const renderBadge = (props: Parameters<typeof NetworkingResourceOriginBadge>[0]) =>
  renderWithProviders(<NetworkingResourceOriginBadge {...props} />, { routerEntries: ['/'] });

describe('NetworkingResourceOriginBadge', () => {
  it('renders a gray filled label for a tenant default', () => {
    renderBadge({ origin: 'default' });

    const label = screen.getByText('System managed').closest('.pf-v6-c-label');
    expect(label).toHaveClass('pf-m-filled');
  });

  it('renders the Auto label for an auto-created resource', () => {
    renderBadge({ origin: 'auto' });

    expect(screen.getByText('Auto')).toBeInTheDocument();
  });

  it('explains the tenant default in a tooltip', async () => {
    const user = userEvent.setup();
    renderBadge({ origin: 'default' });

    await user.hover(screen.getByText('System managed'));

    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Created automatically as a tenant default.',
    );
  });

  it('names the auto-created owner and kind in the tooltip', async () => {
    const user = userEvent.setup();
    renderBadge({
      origin: 'auto',
      labels: {
        'osac.openshift.io/auto-created-for': 'vm-1',
        'osac.openshift.io/auto-created-kind': 'compute_instance',
      },
    });

    await user.hover(screen.getByText('Auto'));

    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Created automatically for virtual machine vm-1. It is deleted with it.',
    );
  });

  it('falls back to a generic auto tooltip without owner labels', async () => {
    const user = userEvent.setup();
    renderBadge({ origin: 'auto' });

    await user.hover(screen.getByText('Auto'));

    expect(await screen.findByRole('tooltip')).toHaveTextContent('Created automatically.');
  });
});
