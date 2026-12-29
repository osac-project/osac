import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import {
  BareMetalInstanceCatalogItemSchema,
  SecurityGroupSchema,
  SecurityGroupState,
  SubnetSchema,
  SubnetState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import { BareMetalNetworkingStep } from './BareMetalNetworkingStep';
import { createEmptyBareMetalInstanceValues, getBareMetalInstanceInitialValues } from './fields';
import {
  expectResourceSelectDisabled,
  expectResourceSelectEnabled,
  getResourceSelectCombobox,
} from '../../../test-utils/resourceSelect';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('BareMetalNetworkingStep', () => {
  it('uses the shared network cards and external IP switch by default', () => {
    renderWithProviders(
      <Formik initialValues={createEmptyBareMetalInstanceValues()} onSubmit={() => undefined}>
        <BareMetalNetworkingStep />
      </Formik>,
    );

    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeChecked();
    expect(screen.getByRole('radio', { name: /Custom network/ })).not.toBeChecked();
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).not.toBeChecked();
  });

  it('shows catalog network attachments when the wizard opens', async () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
      fields: {
        networkAttachments: {
          behavior: {
            case: 'locked',
            value: {
              items: [
                {
                  subnet: { id: 'subnet-1', name: 'subnet-a' },
                  securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
                },
              ],
            },
          },
        },
      },
    });

    renderWithProviders(
      <Formik
        initialValues={getBareMetalInstanceInitialValues(catalogItem)}
        onSubmit={() => undefined}
      >
        <BareMetalNetworkingStep />
      </Formik>,
      {
        apiFixtures: {
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-1',
              metadata: { name: 'vn-prod' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
            create(VirtualNetworkSchema, {
              id: 'vn-2',
              metadata: { name: 'vn-dev' },
              spec: { ipv4Cidr: '10.1.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
          subnets: [
            create(SubnetSchema, {
              id: 'subnet-1',
              metadata: { name: 'subnet-a' },
              spec: { virtualNetwork: { id: 'vn-1', name: 'vn-prod' }, ipv4Cidr: '10.0.1.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-1',
              metadata: { name: 'sg-web' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
      },
    );

    expect(screen.getByRole('radio', { name: /Custom network/ })).toBeChecked();
    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeDisabled();
    expect(screen.getByText('Security groups').closest('label')).toHaveTextContent('*');
    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-prod'),
    );
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-a'));
    await waitFor(() => expect(screen.getByText('sg-web')).toBeInTheDocument());
    expectResourceSelectDisabled(/^Virtual network/);
    expectResourceSelectDisabled(/^Subnet/);
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).not.toBeChecked();
  });

  it('scopes custom networks to the selected project and auto-selects a sole eligible security group', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={createEmptyBareMetalInstanceValues()} onSubmit={() => undefined}>
        <BareMetalNetworkingStep />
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
