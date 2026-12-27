import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik, type FormikTouched, useFormikContext } from 'formik';
import { describe, expect, it } from 'vitest';
import * as yup from 'yup';

import {
  SecurityGroupSchema,
  SecurityGroupState,
  SubnetSchema,
  SubnetState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import type { NetworkAttachmentFormFields } from './networkAttachments';
import NetworkFields from './NetworkFields';
import { type ProvisioningFieldValue, provisioningFieldValue } from './provisioningFieldValue';
import { tIdentity } from '../../../test-utils/i18n';
import {
  expectResourceSelectDisabled,
  getResourceSelectCombobox,
} from '../../../test-utils/resourceSelect';
import { renderWithProviders } from '../../../test-utils/TestProviders';
import { buildNetworkAttachmentSchemas } from '../../../validation/network-attachment';
import { FieldValidationProvider } from '../../Form/FieldValidationContext';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';

interface TestFormValues {
  metadata: { project: string };
  spec: {
    networkAttachment: ProvisioningFieldValue<NetworkAttachmentFormFields>;
    autoExternalIpAttachment: ProvisioningFieldValue<boolean>;
  };
}

const emptyTestValues = (useDefaultNetwork = true): TestFormValues => ({
  metadata: { project: '' },
  spec: {
    networkAttachment: provisioningFieldValue({
      useDefaultNetwork,
      virtualNetwork: emptyResourceSelectValue(),
      subnet: emptyResourceSelectValue(),
      securityGroups: [],
    }),
    autoExternalIpAttachment: provisioningFieldValue(false),
  },
});

const networkAttachmentTestSchema = () => {
  const na = buildNetworkAttachmentSchemas(tIdentity);
  const lockedField = (valueSchema: yup.AnySchema) =>
    yup.object({ value: valueSchema, locked: yup.boolean() });
  return yup.object({
    spec: yup.object({
      networkAttachment: lockedField(
        yup.object({
          useDefaultNetwork: yup.boolean().required(),
          virtualNetwork: na.optionalResourceSelect.when('useDefaultNetwork', {
            is: false,
            then: () => na.requiredVirtualNetwork,
          }),
          subnet: na.optionalResourceSelect.when('useDefaultNetwork', {
            is: false,
            then: () => na.requiredSubnet,
          }),
          securityGroups: na.securityGroupsSchema,
        }),
      ),
    }),
  });
};

const renderFields = (initialValues?: TestFormValues, isDisabled = false) =>
  renderWithProviders(
    <Formik initialValues={initialValues ?? emptyTestValues()} onSubmit={() => undefined}>
      <NetworkFields
        networkAttachmentName="spec.networkAttachment"
        externalIpAttachmentName="spec.autoExternalIpAttachment"
        isDisabled={isDisabled}
      />
    </Formik>,
  );

const NetworkAttachmentValues = () => {
  const { values } = useFormikContext<TestFormValues>();
  return (
    <output aria-label="network attachment values">
      {JSON.stringify(values.spec.networkAttachment.value)}
    </output>
  );
};

describe('NetworkAttachmentFields', () => {
  it('renders the shared network cards and external IP switch', () => {
    renderFields();

    expect(screen.getByRole('radiogroup', { name: 'Network' })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeChecked();
    expect(screen.getByRole('radio', { name: /Custom network/ })).not.toBeChecked();
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).not.toBeChecked();
  });

  it('hides VN, Subnet, and Security Groups pickers when tenant default is selected', () => {
    renderFields();

    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeChecked();
    expect(screen.queryByText('Virtual network')).not.toBeInTheDocument();
    expect(screen.queryByText('Subnet')).not.toBeInTheDocument();
    expect(screen.queryByText('Security groups')).not.toBeInTheDocument();
  });

  it('shows VN, Subnet, and Security Groups pickers when custom network is selected', async () => {
    const user = userEvent.setup();
    renderFields();

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));

    expect(screen.getByText('Virtual network')).toBeInTheDocument();
    expect(screen.getByText('Subnet')).toBeInTheDocument();
    expect(screen.getByText('Security groups')).toBeInTheDocument();
    expect(screen.getByText('Security groups').closest('label')).toHaveTextContent('*');
  });

  it('explains when no ready subnets or security groups exist for the network', async () => {
    const initialValues = emptyTestValues(false);
    initialValues.spec.networkAttachment.value.virtualNetwork = {
      id: 'vn-empty',
      name: 'batz-test',
    };
    renderWithProviders(
      <Formik initialValues={initialValues} onSubmit={() => undefined}>
        <NetworkFields
          networkAttachmentName="spec.networkAttachment"
          externalIpAttachmentName="spec.autoExternalIpAttachment"
        />
      </Formik>,
      {
        apiFixtures: {
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-empty',
              metadata: { name: 'batz-test' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
        },
      },
    );

    expect(
      await screen.findByText(
        'Create a subnet in the selected virtual network first, then return to this step.',
      ),
    ).toBeInTheDocument();
    expectResourceSelectDisabled(/^Subnet/);

    expect(
      await screen.findByText(
        'Create a security group for the selected virtual network first, then return to this step.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Security groups').closest('.pf-v6-c-menu-toggle')).toHaveClass(
      'pf-m-disabled',
    );
  });

  it('clears the selected subnet and security groups when the virtual network changes', async () => {
    const initialValues = emptyTestValues(false);
    initialValues.spec.networkAttachment.value = {
      useDefaultNetwork: false,
      virtualNetwork: { id: 'vn-1', name: 'vn-prod' },
      subnet: { id: 'subnet-1', name: 'subnet-a' },
      securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
    };
    const { user } = renderWithProviders(
      <Formik initialValues={initialValues} onSubmit={() => undefined}>
        <>
          <NetworkFields
            networkAttachmentName="spec.networkAttachment"
            externalIpAttachmentName="spec.autoExternalIpAttachment"
          />
          <NetworkAttachmentValues />
        </>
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
            create(SubnetSchema, {
              id: 'subnet-1b',
              metadata: { name: 'subnet-b' },
              spec: { virtualNetwork: { id: 'vn-1', name: 'vn-prod' }, ipv4Cidr: '10.0.2.0/24' },
              status: { state: SubnetState.READY },
            }),
            create(SubnetSchema, {
              id: 'subnet-2',
              metadata: { name: 'subnet-c' },
              spec: { virtualNetwork: { id: 'vn-2', name: 'vn-dev' }, ipv4Cidr: '10.1.1.0/24' },
              status: { state: SubnetState.READY },
            }),
            create(SubnetSchema, {
              id: 'subnet-2b',
              metadata: { name: 'subnet-d' },
              spec: { virtualNetwork: { id: 'vn-2', name: 'vn-dev' }, ipv4Cidr: '10.1.2.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-1',
              metadata: { name: 'sg-web', project: '' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-1b',
              metadata: { name: 'sg-db', project: '' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-2',
              metadata: { name: 'sg-dev-web', project: '' },
              spec: { virtualNetwork: { id: 'vn-2' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-2b',
              metadata: { name: 'sg-dev-db', project: '' },
              spec: { virtualNetwork: { id: 'vn-2' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
      },
    );

    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-prod'),
    );
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-a'));
    expect(screen.getByText('sg-web')).toBeInTheDocument();

    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(await screen.findByRole('option', { name: 'vn-dev' }));

    await waitFor(() => {
      const value = JSON.parse(
        screen.getByLabelText('network attachment values').textContent ?? '{}',
      ) as NetworkAttachmentFormFields;
      expect(value.virtualNetwork).toEqual({ id: 'vn-2', name: 'vn-dev' });
      expect(value.subnet).toEqual({ id: '', name: '' });
      expect(value.securityGroups).toEqual([]);
    });
    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-dev'),
    );
    expect(screen.queryByText('sg-web')).not.toBeInTheDocument();
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue(''));
  });

  it('does not keep the subnet error after the new network auto-selects its sole subnet', async () => {
    const user = userEvent.setup();
    const initialValues = emptyTestValues(false);
    initialValues.spec.networkAttachment.value.virtualNetwork = { id: 'vn-1', name: 'vn-prod' };

    renderWithProviders(
      <Formik
        initialValues={initialValues}
        validationSchema={networkAttachmentTestSchema()}
        onSubmit={() => undefined}
      >
        <NetworkFields
          networkAttachmentName="spec.networkAttachment"
          externalIpAttachmentName="spec.autoExternalIpAttachment"
        />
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
            create(SubnetSchema, {
              id: 'subnet-2',
              metadata: { name: 'subnet-c' },
              spec: { virtualNetwork: { id: 'vn-2', name: 'vn-dev' }, ipv4Cidr: '10.1.1.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-1',
              metadata: { name: 'sg-web', project: '' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-2',
              metadata: { name: 'sg-dev', project: '' },
              spec: { virtualNetwork: { id: 'vn-2' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
            create(SecurityGroupSchema, {
              id: 'sg-2b',
              metadata: { name: 'sg-dev-db', project: '' },
              spec: { virtualNetwork: { id: 'vn-2' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
      },
    );

    // The sole subnet of vn-1 auto-selects and marks the field touched.
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-a'));

    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(await screen.findByRole('option', { name: 'vn-dev' }));

    // vn-2's sole subnet auto-selects; the transient required error must not stick.
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-c'));
    await waitFor(() => expect(screen.queryByText('Subnet is required')).not.toBeInTheDocument());

    // Switch back: vn-1's subnet list is cached now, so its auto-select runs
    // concurrently with the virtual-network chain's own clear-and-validate.
    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(await screen.findByRole('option', { name: 'vn-prod' }));

    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-a'));
    await waitFor(() => expect(screen.queryByText('Subnet is required')).not.toBeInTheDocument());
  });

  it('clears the attachment chain on project change and defers required errors to submit', async () => {
    const initialValues = emptyTestValues(false);
    initialValues.metadata.project = 'project-a';
    initialValues.spec.networkAttachment.value = {
      useDefaultNetwork: false,
      virtualNetwork: { id: 'vn-1', name: 'vn-prod' },
      subnet: { id: 'subnet-1', name: 'subnet-a' },
      securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
    };
    // The chain was picked through the pickers, so its fields are touched.
    // Formik stores booleans at full field paths even for object values.
    const initialTouched = {
      spec: {
        networkAttachment: {
          value: { virtualNetwork: true, subnet: true, securityGroups: true },
        },
      },
    } as unknown as FormikTouched<TestFormValues>;
    const ChangeProjectButton = () => {
      const { setFieldValue } = useFormikContext<TestFormValues>();
      return (
        <button type="button" onClick={() => void setFieldValue('metadata.project', 'project-b')}>
          Change project
        </button>
      );
    };
    const SubmitButton = () => {
      const { submitForm } = useFormikContext<TestFormValues>();
      return (
        <button type="button" onClick={() => void submitForm()}>
          Submit
        </button>
      );
    };
    const NetworkAttachmentTouched = () => {
      const { touched } = useFormikContext<TestFormValues>();
      return (
        <output aria-label="network attachment touched">
          {JSON.stringify(touched.spec?.networkAttachment?.value ?? {})}
        </output>
      );
    };
    const { user } = renderWithProviders(
      <Formik
        initialValues={initialValues}
        initialTouched={initialTouched}
        validationSchema={networkAttachmentTestSchema()}
        onSubmit={() => undefined}
      >
        <FieldValidationProvider showErrors>
          <NetworkFields
            networkAttachmentName="spec.networkAttachment"
            externalIpAttachmentName="spec.autoExternalIpAttachment"
          />
          <NetworkAttachmentValues />
          <NetworkAttachmentTouched />
          <ChangeProjectButton />
          <SubmitButton />
        </FieldValidationProvider>
      </Formik>,
      {
        apiFixtures: {
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-1',
              metadata: { name: 'vn-prod', project: 'project-a' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
          subnets: [
            create(SubnetSchema, {
              id: 'subnet-1',
              metadata: { name: 'subnet-a' },
              spec: { virtualNetwork: { id: 'vn-1' }, ipv4Cidr: '10.0.1.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-1',
              metadata: { name: 'sg-web', project: 'project-a' },
              spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
      },
    );

    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-prod'),
    );
    expect(screen.getByText('sg-web')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Change project' }));

    await waitFor(() => {
      const value = JSON.parse(
        screen.getByLabelText('network attachment values').textContent ?? '{}',
      ) as NetworkAttachmentFormFields;
      expect(value.virtualNetwork).toEqual({ id: '', name: '' });
      expect(value.subnet).toEqual({ id: '', name: '' });
      expect(value.securityGroups).toEqual([]);
    });
    await waitFor(() => expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue(''));

    // The clear resets the chain to its untouched state and triggers no
    // validation, so no required errors appear before the user moves on.
    await waitFor(() => {
      const touchedState = JSON.parse(
        screen.getByLabelText('network attachment touched').textContent ?? '{}',
      ) as Record<string, unknown>;
      expect(touchedState).toEqual({
        virtualNetwork: false,
        subnet: false,
        securityGroups: false,
      });
    });
    expect(screen.queryByText('Virtual network is required')).not.toBeInTheDocument();
    expect(screen.queryByText('Subnet is required')).not.toBeInTheDocument();
    expect(screen.queryByText('At least one security group is required')).not.toBeInTheDocument();

    // Moving on (the wizard's Next) validates the form and reveals them.
    await user.click(screen.getByRole('button', { name: 'Submit' }));
    expect(await screen.findByText('Virtual network is required')).toBeInTheDocument();
    expect(screen.getByText('Subnet is required')).toBeInTheDocument();
    expect(screen.getByText('At least one security group is required')).toBeInTheDocument();
  });

  it('hides pickers when switching back to tenant default', async () => {
    const user = userEvent.setup();
    renderFields();

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));
    expect(screen.getByText('Virtual network')).toBeInTheDocument();

    await user.click(screen.getByRole('radio', { name: /Tenant default/ }));
    expect(screen.queryByText('Virtual network')).not.toBeInTheDocument();
  });

  it('renders the workload-specific external IP helper when enabled', async () => {
    const { user } = renderWithProviders(
      <Formik initialValues={emptyTestValues()} onSubmit={() => undefined}>
        <NetworkFields
          networkAttachmentName="spec.networkAttachment"
          externalIpAttachmentName="spec.autoExternalIpAttachment"
          autoExternalIpHelperText="Provision external IPs automatically."
        />
      </Formik>,
    );

    await user.click(screen.getByRole('switch', { name: 'Auto-attach external IP' }));
    expect(screen.getByText('Provision external IPs automatically.')).toBeInTheDocument();
  });

  it('does not display validation errors on initial render', () => {
    renderFields(emptyTestValues(false));

    expect(screen.queryByText('Virtual network is required')).not.toBeInTheDocument();
    expect(screen.queryByText('Subnet is required')).not.toBeInTheDocument();
  });

  it('disables the network cards and pickers together', () => {
    renderFields(emptyTestValues(false), true);

    expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeDisabled();
    expect(screen.getByRole('radio', { name: /Custom network/ })).toBeDisabled();
    expectResourceSelectDisabled(/^Virtual network/);
    expectResourceSelectDisabled(/^Subnet/);
    expect(screen.getByLabelText(/^Security groups/).closest('.pf-v6-c-menu-toggle')).toHaveClass(
      'pf-m-disabled',
    );
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).toBeDisabled();
  });

  it('disables auto external IP from its own catalog policy', () => {
    renderFields({
      ...emptyTestValues(),
      spec: {
        ...emptyTestValues().spec,
        autoExternalIpAttachment: provisioningFieldValue(false, true),
      },
    });

    expect(screen.getByRole('radio', { name: /Tenant default/ })).not.toBeDisabled();
    expect(screen.getByRole('switch', { name: 'Auto-attach external IP' })).toBeDisabled();
  });

  it('resolves the parent virtual network from a catalog subnet so attachments display', async () => {
    renderWithProviders(
      <Formik
        initialValues={{
          ...emptyTestValues(false),
          spec: {
            ...emptyTestValues(false).spec,
            networkAttachment: provisioningFieldValue({
              ...emptyTestValues(false).spec.networkAttachment.value,
              subnet: { id: 'subnet-1', name: 'subnet-a' },
              securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
            }),
          },
        }}
        onSubmit={() => undefined}
      >
        <NetworkFields
          networkAttachmentName="spec.networkAttachment"
          externalIpAttachmentName="spec.autoExternalIpAttachment"
        />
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

    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-prod'),
    );
    await waitFor(() => expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-a'));
  });

  it('shows a load error with retry when catalog subnet lookup fails', async () => {
    renderWithProviders(
      <Formik
        initialValues={{
          ...emptyTestValues(false),
          spec: {
            ...emptyTestValues(false).spec,
            networkAttachment: provisioningFieldValue({
              ...emptyTestValues(false).spec.networkAttachment.value,
              subnet: { id: 'subnet-1', name: 'subnet-a' },
            }),
          },
        }}
        onSubmit={() => undefined}
      >
        <NetworkFields
          networkAttachmentName="spec.networkAttachment"
          externalIpAttachmentName="spec.autoExternalIpAttachment"
        />
      </Formik>,
      {
        transportOverrides: {
          onSubnetGet: () => {
            throw new ConnectError('subnet unavailable', Code.Unavailable);
          },
        },
      },
    );

    expect(await screen.findByText('Could not load subnet')).toBeInTheDocument();
    expect(screen.getByText('subnet unavailable')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument();
  });
});
