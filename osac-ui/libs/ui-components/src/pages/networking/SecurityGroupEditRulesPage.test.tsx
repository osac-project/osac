import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  ErrorInfoSchema,
  Protocol,
  type SecurityGroup,
  SecurityGroupSchema,
  SecurityGroupState,
  type SecurityGroupsUpdateRequest,
  SecurityGroupsUpdateResponseSchema,
} from '@osac/types';

import { SecurityGroupEditRulesPage } from './SecurityGroupEditRulesPage';
import { SECURITY_GROUP_ICMP_UNSUPPORTED_REASON } from '../../components/networking/securityGroupRuleUtils';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

// These pages type into every rule field and validate on each change.
vi.setConfig({ testTimeout: 20_000 });

const EDIT_PATH = '/networking/security-groups/sg-1/edit-rules';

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

const renderPage = (options?: {
  group?: SecurityGroup;
  transportOverrides?: MockTransportOverrides;
}) =>
  renderWithProviders(
    <Routes>
      <Route
        path="/networking/security-groups/:id/edit-rules"
        element={<SecurityGroupEditRulesPage />}
      />
      <Route path="/networking/security-groups/:id" element={<div>security-group-details</div>} />
      <Route path="/networking/security-groups" element={<div>security-groups-list</div>} />
    </Routes>,
    {
      routerEntries: [EDIT_PATH],
      apiFixtures: { securityGroups: [options?.group ?? securityGroup()] },
      transportOverrides: options?.transportOverrides,
    },
  );

const section = (name: 'Inbound rules' | 'Outbound rules') =>
  within(screen.getByRole('group', { name }));

describe('SecurityGroupEditRulesPage', () => {
  it('renders the page and loads the current rules in form order', async () => {
    renderPage();

    expect(await screen.findByRole('group', { name: 'Inbound rules' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Edit rules' })).toBeInTheDocument();
    expect(
      screen.getByText('Saving replaces every rule of the group on each workload that uses it.'),
    ).toBeInTheDocument();

    const ingress = section('Inbound rules');
    const protocols = ingress.getAllByLabelText(/^Protocol/);
    expect(protocols).toHaveLength(2);
    expect(protocols[0]).toHaveTextContent('TCP');
    expect(protocols[1]).toHaveTextContent('ICMP');
    expect(ingress.getAllByLabelText('Port from')).toHaveLength(1);
    expect(ingress.getAllByLabelText(/IPv4 CIDR/)[1]).toHaveValue('10.20.0.0/16');

    expect(section('Outbound rules').getByLabelText(/^Protocol/)).toHaveTextContent('All');
  });

  it('saves exactly one Update with both complete rule lists', async () => {
    let captured: SecurityGroupsUpdateRequest | undefined;
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: (request) => {
          captured = request;
          return create(SecurityGroupsUpdateResponseSchema, {});
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(section('Inbound rules').getAllByRole('button', { name: 'Remove' })[1]);
    await user.click(section('Outbound rules').getByRole('button', { name: 'Remove' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('security-group-details', {}, { timeout: 10_000 }),
    ).toBeInTheDocument();
    expect(captured?.object?.id).toBe('sg-1');
    expect(captured?.object?.spec?.ingress).toEqual([
      expect.objectContaining({
        protocol: Protocol.TCP,
        portFrom: 443,
        portTo: 443,
        ipv4Cidr: '0.0.0.0/0',
      }),
    ]);
    expect(captured?.object?.spec?.egress).toEqual([]);
    expect(captured?.object?.metadata).toBeUndefined();
  });

  it('adds a new inbound rule and sends both lists', async () => {
    let captured: SecurityGroupsUpdateRequest | undefined;
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: (request) => {
          captured = request;
          return create(SecurityGroupsUpdateResponseSchema, {});
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(section('Inbound rules').getByRole('button', { name: 'Add rule' }));
    const ingress = section('Inbound rules');
    await user.type(ingress.getAllByLabelText('Port from')[1], '80');
    await user.type(ingress.getAllByLabelText('Port to')[1], '80');
    await user.type(ingress.getAllByLabelText(/IPv4 CIDR/)[2], '0.0.0.0/0');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('security-group-details', {}, { timeout: 10_000 }),
    ).toBeInTheDocument();
    expect(captured?.object?.spec?.ingress).toEqual([
      expect.objectContaining({
        protocol: Protocol.TCP,
        portFrom: 443,
        portTo: 443,
        ipv4Cidr: '0.0.0.0/0',
      }),
      expect.objectContaining({ protocol: Protocol.ICMP, ipv4Cidr: '10.20.0.0/16' }),
      expect.objectContaining({
        protocol: Protocol.TCP,
        portFrom: 80,
        portTo: 80,
        ipv4Cidr: '0.0.0.0/0',
      }),
    ]);
  });

  it('discards changes on Cancel without sending an Update', async () => {
    let updates = 0;
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          updates += 1;
          return create(SecurityGroupsUpdateResponseSchema, {});
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(section('Inbound rules').getByRole('button', { name: 'Add rule' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(screen.getByText('security-group-details')).toBeInTheDocument();
    expect(updates).toBe(0);
  });

  it.each([
    [
      'an automatic group',
      securityGroup({
        metadata: { name: 'web-sg', labels: { 'osac.openshift.io/auto-created': 'true' } },
      }),
      'Automatic security group rules cannot be edited.',
    ],
    [
      'a DELETING group',
      securityGroup({ status: { state: SecurityGroupState.DELETING } }),
      'Rules cannot be edited while the security group is being deleted.',
    ],
    [
      'a PENDING group',
      securityGroup({ status: { state: SecurityGroupState.PENDING } }),
      'Available when the security group is Ready or Failed.',
    ],
    [
      'a READY group that is updating',
      securityGroup({ status: { state: SecurityGroupState.READY, message: 'Updating rules' } }),
      'Available when the security group is Ready or Failed.',
    ],
  ])('refuses to edit %s', async (_label, group, reason) => {
    renderPage({ group: group });

    expect(await screen.findByText(reason)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
  });

  it('allows a FAILED group to be edited', async () => {
    renderPage({ group: securityGroup({ status: { state: SecurityGroupState.FAILED } }) });

    expect(await screen.findByRole('button', { name: 'Save' })).toBeInTheDocument();
  });

  it('shows a server rejection and keeps the edited rows', async () => {
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          throw new ConnectError('quota exceeded', Code.ResourceExhausted);
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(section('Outbound rules').getByRole('button', { name: 'Remove' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Failed to save rules')).toBeInTheDocument();
    expect(screen.getByText('quota exceeded')).toBeInTheDocument();
    expect(section('Inbound rules').getAllByLabelText(/^Protocol/)).toHaveLength(2);
    expect(
      section('Outbound rules').getByText('Outbound traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
  });

  it('explains an ICMP rejection on the ICMP row', async () => {
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          throw new ConnectError(
            'Kubernetes Manager: protocol ICMP is not supported by this network manager',
            Code.InvalidArgument,
            undefined,
            [
              {
                desc: ErrorInfoSchema,
                value: { reason: SECURITY_GROUP_ICMP_UNSUPPORTED_REASON },
              },
            ],
          );
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText(
        'This ICMP rule was rejected. Remove it or use All, which also allows TCP and UDP.',
      ),
    ).toBeInTheDocument();
  });

  it('does not explain an ICMP message that is not a capability rejection', async () => {
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupUpdate: () => {
          throw new ConnectError(
            'ingress rule at index 0: icmp and all rules must not set port_from or port_to',
            Code.InvalidArgument,
          );
        },
      },
    });
    await screen.findByRole('group', { name: 'Inbound rules' });

    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Failed to save rules')).toBeInTheDocument();
    expect(
      screen.queryByText(
        'This ICMP rule was rejected. Remove it or use All, which also allows TCP and UDP.',
      ),
    ).not.toBeInTheDocument();
  });
});
