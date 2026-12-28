import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import type { NATGateway } from '@osac/types';
import { NATGatewayState } from '@osac/types';

import NatGatewayField from './NatGatewayField';
import { renderWithProviders } from '../../test-utils/TestProviders';

const natGateway = {
  id: 'nat-1',
  metadata: { name: 'nat-egress', creationTimestamp: { seconds: 1750000000n, nanos: 0 } },
  spec: { virtualNetwork: { id: 'vn-1' }, externalIp: { id: 'eip-1' } },
  status: {
    state: NATGatewayState.NAT_GATEWAY_STATE_FAILED,
    message: 'NATGateway dependencies changed while the provider operation was running',
  },
} as NATGateway;

const address = '203.0.113.10';

describe('NatGatewayField', () => {
  it('renders a dash when no NAT gateway is attached', () => {
    renderWithProviders(<NatGatewayField natGatewayWithAddress={undefined} />);

    expect(screen.getByText('—')).toBeInTheDocument();
  });

  it('shows the create link in the empty state when requested', () => {
    renderWithProviders(<NatGatewayField natGatewayWithAddress={undefined} showCreateLink />);

    expect(screen.getByText('Not configured')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Create NAT gateway' })).toHaveAttribute(
      'href',
      '/networking/nat-gateways/create',
    );
  });

  it('shows the NAT gateway name and status inline', () => {
    renderWithProviders(<NatGatewayField natGatewayWithAddress={{ natGateway, address }} />);

    expect(screen.getByRole('button', { name: 'View NAT gateway nat-egress' })).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.queryByText(address)).not.toBeInTheDocument();
  });

  it('shows the address underneath when requested', () => {
    renderWithProviders(
      <NatGatewayField natGatewayWithAddress={{ natGateway, address }} showAddress />,
    );

    expect(screen.getByText(address)).toBeInTheDocument();
  });

  it('opens a popover with the NAT gateway details', async () => {
    const { user } = renderWithProviders(
      <NatGatewayField natGatewayWithAddress={{ natGateway, address }} />,
    );

    await user.click(screen.getByRole('button', { name: 'View NAT gateway nat-egress' }));

    expect(await screen.findByText('External IP')).toBeInTheDocument();
    expect(screen.getByText(address)).toBeInTheDocument();
    expect(screen.getByText('Created')).toBeInTheDocument();
    expect(
      screen.getByText('NATGateway dependencies changed while the provider operation was running'),
    ).toBeInTheDocument();
  });
});
