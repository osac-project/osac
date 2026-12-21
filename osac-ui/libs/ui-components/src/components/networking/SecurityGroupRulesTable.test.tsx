import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import { Protocol, type SecurityRule } from '@osac/types';

import { SecurityGroupRulesTable } from './SecurityGroupRulesTable';

const mockRules: SecurityRule[] = [
  {
    $typeName: 'osac.public.v1.SecurityRule',
    protocol: Protocol.TCP,
    portFrom: 80,
    portTo: 80,
    ipv4Cidr: '0.0.0.0/0',
  },
  {
    $typeName: 'osac.public.v1.SecurityRule',
    protocol: Protocol.UDP,
    portFrom: 53,
    portTo: 53,
  },
  {
    $typeName: 'osac.public.v1.SecurityRule',
    protocol: Protocol.ICMP,
    ipv4Cidr: '10.0.0.0/8',
  },
];

describe('SecurityGroupRulesTable', () => {
  it('renders an empty state for ingress and explains the effect', () => {
    render(<SecurityGroupRulesTable rules={[]} direction="ingress" />);

    expect(screen.getByRole('heading', { name: 'No inbound rules' })).toBeInTheDocument();
    expect(
      screen.getByText('Incoming traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
  });

  it('renders an empty state for egress and explains the effect', () => {
    render(<SecurityGroupRulesTable rules={[]} direction="egress" />);

    expect(screen.getByRole('heading', { name: 'No outbound rules' })).toBeInTheDocument();
    expect(
      screen.getByText('Outgoing traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
  });

  it('offers a link Edit rules action in the empty state when provided', async () => {
    const user = userEvent.setup();
    const onEditRules = vi.fn();
    render(<SecurityGroupRulesTable rules={[]} direction="ingress" onEditRules={onEditRules} />);

    const button = screen.getByRole('button', { name: 'Edit rules' });
    expect(button).toHaveClass('pf-m-link');
    expect(button).not.toHaveClass('pf-m-primary');

    await user.click(button);

    expect(onEditRules).toHaveBeenCalled();
  });

  it('omits the Edit rules action when no handler is provided', () => {
    render(<SecurityGroupRulesTable rules={[]} direction="ingress" />);

    expect(screen.queryByRole('button', { name: 'Edit rules' })).not.toBeInTheDocument();
  });

  it('renders protocol, port range and source CIDR columns', () => {
    render(<SecurityGroupRulesTable rules={mockRules} direction="ingress" />);

    const table = screen.getByRole('grid', { name: 'Ingress rules' });
    expect(within(table).getByText('Protocol')).toBeInTheDocument();
    expect(within(table).getByText('Port range')).toBeInTheDocument();
    expect(within(table).getByText('Source CIDR')).toBeInTheDocument();
  });

  it('renders destination CIDR for egress rules', () => {
    render(<SecurityGroupRulesTable rules={mockRules} direction="egress" />);

    const table = screen.getByRole('grid', { name: 'Egress rules' });
    expect(within(table).getByText('Destination CIDR')).toBeInTheDocument();
  });

  it('shows each rule in form order with its formatted values', () => {
    render(<SecurityGroupRulesTable rules={mockRules} direction="ingress" />);

    const rows = within(screen.getByRole('grid', { name: 'Ingress rules' })).getAllByRole('row');
    expect(rows).toHaveLength(4);

    expect(within(rows[1]).getByText('TCP')).toBeInTheDocument();
    expect(within(rows[1]).getByText('80')).toBeInTheDocument();
    expect(within(rows[1]).getByText('0.0.0.0/0')).toBeInTheDocument();

    expect(within(rows[2]).getByText('UDP')).toBeInTheDocument();
    expect(within(rows[2]).getByText('53')).toBeInTheDocument();
    expect(within(rows[2]).getByText('—')).toBeInTheDocument();

    expect(within(rows[3]).getByText('ICMP')).toBeInTheDocument();
    expect(within(rows[3]).getByText('10.0.0.0/8')).toBeInTheDocument();
  });

  it('offers no per-rule add, edit, or delete controls', () => {
    render(<SecurityGroupRulesTable rules={mockRules} direction="ingress" />);

    expect(screen.queryByRole('button', { name: /Add rule/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Edit/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Delete/i })).not.toBeInTheDocument();
  });

  it('marks stored ICMP rules as possibly unsupported', () => {
    render(<SecurityGroupRulesTable rules={mockRules} direction="ingress" />);

    const table = screen.getByRole('grid', { name: 'Ingress rules' });
    expect(within(table).getByLabelText('ICMP rule may not be supported')).toBeInTheDocument();
  });

  it('does not mark other protocols', () => {
    render(<SecurityGroupRulesTable rules={[mockRules[0]]} direction="ingress" />);

    expect(screen.queryByLabelText('ICMP rule may not be supported')).not.toBeInTheDocument();
  });

  it('renders a single port once when from and to match', () => {
    render(
      <SecurityGroupRulesTable
        rules={[
          {
            $typeName: 'osac.public.v1.SecurityRule',
            protocol: Protocol.TCP,
            portFrom: 443,
            portTo: 443,
            ipv4Cidr: '0.0.0.0/0',
          },
        ]}
        direction="ingress"
      />,
    );

    expect(screen.getByText('443')).toBeInTheDocument();
    expect(screen.queryByText('443-443')).not.toBeInTheDocument();
  });
});
