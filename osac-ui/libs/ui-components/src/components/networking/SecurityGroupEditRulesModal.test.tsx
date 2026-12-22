import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  Protocol,
  type SecurityGroup,
  SecurityGroupSchema,
  SecurityGroupState,
  type SecurityGroupsUpdateRequest,
  SecurityGroupsUpdateResponseSchema,
} from '@osac/types';

import SecurityGroupEditRulesModal from './SecurityGroupEditRulesModal';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.setConfig({ testTimeout: 20_000 });

const securityGroup = (overrides: Record<string, unknown> = {}) =>
  create(SecurityGroupSchema, {
    id: 'sg-1',
    metadata: { name: 'web-sg' },
    spec: {
      virtualNetwork: { id: 'vn-1' },
      ingress: [
        { protocol: Protocol.TCP, portFrom: 443, portTo: 443, ipv4Cidr: '0.0.0.0/0' },
        { protocol: Protocol.ICMP, ipv4Cidr: '10.20.0.0/16' },
      ],
      egress: [{ protocol: Protocol.ALL, ipv4Cidr: '0.0.0.0/0' }],
    },
    status: { state: SecurityGroupState.READY },
    ...overrides,
  });

const renderModal = (options?: {
  group?: SecurityGroup;
  transportOverrides?: MockTransportOverrides;
}) => {
  const onClose = vi.fn();
  const onSaved = vi.fn();
  const result = renderWithProviders(
    <SecurityGroupEditRulesModal
      securityGroup={options?.group ?? securityGroup()}
      onClose={onClose}
      onSaved={onSaved}
    />,
    {
      routerEntries: ['/networking/security-groups/sg-1'],
      apiFixtures: { securityGroups: [options?.group ?? securityGroup()] },
      transportOverrides: options?.transportOverrides,
    },
  );
  return { ...result, onClose, onSaved };
};

const section = (name: 'Inbound rules' | 'Outbound rules') =>
  within(screen.getByRole('group', { name }));

describe('SecurityGroupEditRulesModal', () => {
  it('loads the current rules in form order', () => {
    renderModal();

    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Edit rules' })).toBeInTheDocument();

    const ingress = section('Inbound rules');
    const protocols = ingress.getAllByLabelText(/^Protocol/);
    expect(protocols).toHaveLength(2);
    expect(protocols[0]).toHaveTextContent('TCP');
    expect(protocols[1]).toHaveTextContent('ICMP');
    expect(ingress.getAllByLabelText(/IPv4 CIDR/)[1]).toHaveValue('10.20.0.0/16');

    expect(section('Outbound rules').getByLabelText(/^Protocol/)).toHaveTextContent('All');
  });

  it('saves exactly one Update with both complete rule lists', async () => {
    let captured: SecurityGroupsUpdateRequest | undefined;
    const { user, onClose, onSaved } = renderModal({
      transportOverrides: {
        onSecurityGroupUpdate: (request) => {
          captured = request;
          return create(SecurityGroupsUpdateResponseSchema, {});
        },
      },
    });

    await user.click(section('Inbound rules').getAllByRole('button', { name: 'Remove' })[1]);
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await vi.waitFor(() => {
      expect(onSaved).toHaveBeenCalled();
      expect(onClose).toHaveBeenCalled();
    });
    expect(captured?.object?.id).toBe('sg-1');
    expect(captured?.object?.spec?.ingress).toEqual([
      expect.objectContaining({
        protocol: Protocol.TCP,
        portFrom: 443,
        portTo: 443,
        ipv4Cidr: '0.0.0.0/0',
      }),
    ]);
    expect(captured?.object?.spec?.egress).toEqual([
      expect.objectContaining({ protocol: Protocol.ALL, ipv4Cidr: '0.0.0.0/0' }),
    ]);
  });

  it('closes without saving on Cancel', async () => {
    let called = false;
    const { user, onClose } = renderModal({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          called = true;
          return create(SecurityGroupsUpdateResponseSchema, {});
        },
      },
    });

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(onClose).toHaveBeenCalled();
    expect(called).toBe(false);
  });

  it('shows the server rejection and keeps the rows', async () => {
    const { user, onClose } = renderModal({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          throw new ConnectError('protocol icmp is not supported', Code.InvalidArgument);
        },
      },
    });

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('protocol icmp is not supported')).toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    expect(section('Inbound rules').getAllByLabelText(/^Protocol/)).toHaveLength(2);
  });

  it('locks the editor while a save is pending', async () => {
    let resolveUpdate:
      | ((value: ReturnType<typeof create<typeof SecurityGroupsUpdateResponseSchema>>) => void)
      | undefined;
    const { user, onClose } = renderModal({
      transportOverrides: {
        onSecurityGroupUpdate: () =>
          new Promise((resolve) => {
            // Held until the assertions below ran, then the save completes.
            resolveUpdate = resolve;
          }),
      },
    });

    const inbound = section('Inbound rules');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(inbound.getAllByRole('button', { name: 'Remove' })[0]).toBeDisabled();
    expect(inbound.getByRole('button', { name: 'Add rule' })).toBeDisabled();
    expect(inbound.getAllByLabelText(/IPv4 CIDR/)[0]).toBeDisabled();

    resolveUpdate?.(create(SecurityGroupsUpdateResponseSchema, {}));
    await vi.waitFor(() => expect(onClose).toHaveBeenCalled());
  });
});
