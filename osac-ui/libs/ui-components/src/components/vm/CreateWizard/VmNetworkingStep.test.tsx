import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import {
  SecurityGroupSchema,
  SecurityGroupState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import { createEmptyComputeInstanceValues } from './fields';
import { VmNetworkingStep } from './VmNetworkingStep';
import { expectResourceSelectEnabled } from '../../../test-utils/resourceSelect';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('VmNetworkingStep', () => {
  it('uses the shared network cards, custom pickers, and external IP switch', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={createEmptyComputeInstanceValues()} onSubmit={() => undefined}>
        <VmNetworkingStep />
      </Formik>,
    );

    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeChecked();
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).not.toBeChecked();

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));

    expect(screen.getByText('Virtual network')).toBeInTheDocument();
    expect(screen.getByText('Subnet')).toBeInTheDocument();
    expect(screen.getByText('Security groups')).toBeInTheDocument();
    expect(screen.getByText('Security groups').closest('label')).toHaveTextContent('*');

    await user.click(screen.getByRole('switch', { name: 'Auto-attach external IP' }));
    expect(
      screen.getByText('Automatically provision an external IP for this virtual machine.'),
    ).toBeInTheDocument();
  });

  it('scopes custom networks to the selected project and auto-selects a sole eligible security group', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={createEmptyComputeInstanceValues()} onSubmit={() => undefined}>
        <VmNetworkingStep />
      </Formik>,
      {
        apiFixtures: {
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-1',
              metadata: { name: 'vn-prod', project: '' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
            create(VirtualNetworkSchema, {
              id: 'vn-other',
              metadata: { name: 'other-project-network', project: 'project-b' },
              spec: { ipv4Cidr: '10.1.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-only',
              metadata: { name: 'sole-group', project: '' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-other',
              metadata: { name: 'other-project-group', project: 'project-b' },
              spec: { virtualNetwork: { id: 'vn-other' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
      },
    );

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));
    await waitFor(() => expectResourceSelectEnabled(/^Virtual network/));
    await user.click(screen.getByLabelText(/^Virtual network/));
    expect(await screen.findByRole('option', { name: 'vn-prod' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'other-project-network' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('option', { name: 'vn-prod' }));

    await waitFor(() => expect(screen.getByText('sole-group')).toBeInTheDocument());
    expect(screen.queryByText('other-project-group')).not.toBeInTheDocument();
  });
});
