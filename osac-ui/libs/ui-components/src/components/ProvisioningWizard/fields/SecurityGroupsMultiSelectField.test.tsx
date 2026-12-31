import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik, useFormikContext } from 'formik';
import { describe, expect, it } from 'vitest';
import * as yup from 'yup';

import { SecurityGroupSchema, SecurityGroupState, type VirtualNetwork } from '@osac/types';

import SecurityGroupsMultiSelectField from './SecurityGroupsMultiSelectField';
import { tIdentity } from '../../../test-utils/i18n';
import {
  type RenderWithProvidersOptions,
  renderWithProviders,
} from '../../../test-utils/TestProviders';
import { buildNetworkAttachmentSchemas } from '../../../validation/network-attachment';
import { FieldValidationProvider } from '../../Form/FieldValidationContext';
import { type ResourceSelectValue } from '../../Form/resourceSelectValue';

interface TestValues {
  metadata: { project: string };
  useDefaultNetwork: boolean;
  virtualNetwork: ResourceSelectValue;
  securityGroups: ResourceSelectValue[];
}

const makeGroup = ({
  id,
  name,
  project = '',
  ready = true,
  defaultLabel = false,
  virtualNetwork = 'vn-1',
}: {
  id: string;
  name: string;
  project?: string;
  ready?: boolean;
  defaultLabel?: boolean;
  virtualNetwork?: string;
}) =>
  create(SecurityGroupSchema, {
    id,
    metadata: {
      name,
      project,
      labels: defaultLabel ? { 'osac.openshift.io/default': 'true' } : {},
    },
    spec: { virtualNetwork: { id: virtualNetwork } },
    status: { state: ready ? SecurityGroupState.READY : SecurityGroupState.PENDING },
  });

const baseValues = (overrides: Partial<TestValues> = {}): TestValues => ({
  metadata: { project: 'project-a' },
  useDefaultNetwork: false,
  virtualNetwork: { id: 'vn-1', name: 'vn-prod' },
  securityGroups: [],
  ...overrides,
});

const TestFormContent = () => {
  const { values, setFieldValue, submitForm } = useFormikContext<TestValues>();
  return (
    <>
      <SecurityGroupsMultiSelectField name="securityGroups" virtualNetworkName="virtualNetwork" />
      <output aria-label="selected security groups">{JSON.stringify(values.securityGroups)}</output>
      <button
        type="button"
        onClick={() => {
          void setFieldValue('virtualNetwork', { id: '', name: '' });
          void setFieldValue('securityGroups', []);
        }}
      >
        Clear network
      </button>
      <button
        type="button"
        onClick={() => void setFieldValue('virtualNetwork', { id: 'vn-1', name: 'vn-prod' })}
      >
        Restore network
      </button>
      <button type="button" onClick={() => void submitForm()}>
        Submit
      </button>
    </>
  );
};

const renderField = ({
  values = baseValues(),
  securityGroups,
  virtualNetworks,
  transportOverrides,
  validationSchema,
  showErrors = false,
}: {
  values?: TestValues;
  securityGroups?: ReturnType<typeof makeGroup>[];
  virtualNetworks?: VirtualNetwork[];
  transportOverrides?: RenderWithProvidersOptions['transportOverrides'];
  validationSchema?: yup.AnyObjectSchema;
  showErrors?: boolean;
}) => {
  const form = (
    <Formik
      initialValues={values}
      validationSchema={validationSchema}
      validateOnMount={Boolean(validationSchema)}
      onSubmit={() => undefined}
    >
      <TestFormContent />
    </Formik>
  );
  return renderWithProviders(
    showErrors ? <FieldValidationProvider showErrors>{form}</FieldValidationProvider> : form,
    { apiFixtures: { securityGroups, virtualNetworks }, transportOverrides },
  );
};

const selectedGroups = () => screen.getByLabelText('selected security groups');

const securityGroupControl = () => screen.getByLabelText(/^Security groups/);

const securityGroupToggle = (): HTMLElement => {
  const control = securityGroupControl();
  const root = control.closest('.pf-v6-c-menu-toggle');
  return root instanceof HTMLElement ? root : control;
};

describe('SecurityGroupsMultiSelectField', () => {
  it('marks the field required and shows an accessible error when empty', async () => {
    const na = buildNetworkAttachmentSchemas(tIdentity);
    const validationSchema = yup.object({
      metadata: yup.object({ project: yup.string() }),
      useDefaultNetwork: yup.boolean(),
      virtualNetwork: yup.object({ id: yup.string(), name: yup.string() }),
      securityGroups: na.securityGroupsSchema,
    });

    renderField({ securityGroups: [], validationSchema, showErrors: true });

    expect(await screen.findByText('At least one security group is required')).toBeInTheDocument();
    expect(screen.getByText('Security groups').closest('label')).toHaveTextContent('*');
    expect(securityGroupToggle()).toHaveAttribute('aria-invalid', 'true');
    expect(securityGroupToggle()).toHaveAttribute(
      'aria-describedby',
      'securityGroups-helper-error',
    );
    expect(selectedGroups()).toHaveTextContent('[]');
  });

  it('explains when no ready security groups exist for the network', async () => {
    renderField({ securityGroups: [] });

    expect(
      await screen.findByText(
        'Create a security group for the selected virtual network first, then return to this step.',
      ),
    ).toBeInTheDocument();
    expect(securityGroupToggle().closest('.pf-v6-c-menu-toggle')).toHaveClass('pf-m-disabled');
  });

  it('auto-selects the sole eligible group and scopes the query to the selected network only', async () => {
    const filters: string[] = [];
    const { user } = renderField({
      securityGroups: [
        makeGroup({ id: 'sg-only', name: 'sole-group', project: 'project-a' }),
        makeGroup({ id: 'sg-pending', name: 'pending-group', project: 'project-a', ready: false }),
        makeGroup({
          id: 'sg-other-network',
          name: 'other-network-group',
          project: 'project-a',
          virtualNetwork: 'vn-2',
        }),
      ],
      transportOverrides: {
        onSecurityGroupList: (req) => filters.push((req as { filter?: string }).filter ?? ''),
      },
    });

    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );
    expect(securityGroupToggle()).not.toHaveAttribute('aria-invalid', 'true');
    expect(securityGroupToggle()).not.toHaveClass('osac-non-clearable-select');
    // Chips stay clearable even for the auto-selected sole group; removing it
    // is a user decision the auto-select must not undo.
    await user.click(await screen.findByRole('button', { name: 'Close sole-group' }));
    await waitFor(() => expect(selectedGroups()).toHaveTextContent('[]'));
    expect(filters.at(-1)).toBe(
      `this.spec.virtual_network.id == "vn-1" && this.status.state == ${SecurityGroupState.READY}`,
    );
  });

  it('re-applies sole-group auto-selection when returning to a previous scope', async () => {
    const { user } = renderField({
      values: baseValues({
        securityGroups: [{ id: 'sg-only', name: 'sole-group' }],
      }),
      securityGroups: [
        makeGroup({ id: 'sg-only', name: 'sole-group', project: 'project-a' }),
        makeGroup({
          id: 'sg-other-network',
          name: 'other-network-group',
          project: 'project-a',
          virtualNetwork: 'vn-2',
        }),
      ],
    });

    await waitFor(() =>
      expect(securityGroupToggle().closest('.pf-v6-c-menu-toggle')).not.toHaveClass(
        'pf-m-disabled',
      ),
    );
    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );

    await user.click(screen.getByRole('button', { name: 'Clear network' }));
    await waitFor(() => expect(selectedGroups()).toHaveTextContent('[]'));

    await user.click(screen.getByRole('button', { name: 'Restore network' }));
    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );
  });

  it('does not auto-select when several groups are eligible', async () => {
    const { user } = renderField({
      securityGroups: [
        makeGroup({ id: 'sg-a', name: 'team-a-group', project: 'project-a' }),
        makeGroup({ id: 'sg-b', name: 'team-a-other', project: 'project-a' }),
      ],
    });

    await waitFor(() =>
      expect(securityGroupToggle().closest('.pf-v6-c-menu-toggle')).not.toHaveClass(
        'pf-m-disabled',
      ),
    );
    expect(selectedGroups()).toHaveTextContent('[]');

    await user.click(securityGroupControl());
    await user.click(await screen.findByRole('option', { name: 'team-a-group' }));
    expect(selectedGroups()).toHaveTextContent('[{"id":"sg-a","name":"team-a-group"}]');

    // With several eligible groups the selection is manual, so the chip keeps
    // its close button and the toggle stays clearable.
    expect(securityGroupToggle()).not.toHaveClass('osac-non-clearable-select');
    const chipClose = await screen.findByRole('button', { name: 'Close team-a-group' });
    await user.click(chipClose);
    await waitFor(() => expect(selectedGroups()).toHaveTextContent('[]'));
  });

  it('keeps the selection empty after the user explicitly removes the sole group', async () => {
    const { user } = renderField({
      securityGroups: [makeGroup({ id: 'sg-only', name: 'sole-group', project: 'project-a' })],
    });

    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );

    await user.click(securityGroupControl());
    await user.click(await screen.findByRole('option', { name: 'sole-group' }));
    await waitFor(() => expect(selectedGroups()).toHaveTextContent('[]'));
  });

  it('offers every ready group attached to the selected network regardless of project', async () => {
    const { user } = renderField({
      securityGroups: [
        makeGroup({ id: 'sg-a', name: 'team-a-group', project: 'project-a' }),
        makeGroup({
          id: 'sg-default',
          name: 'tenant-default-group',
          project: '',
          defaultLabel: true,
        }),
        makeGroup({ id: 'sg-b', name: 'team-b-group', project: 'project-b' }),
        makeGroup({ id: 'sg-pending', name: 'pending-group', project: 'project-a', ready: false }),
        makeGroup({
          id: 'sg-other-network',
          name: 'other-network-group',
          project: 'project-a',
          virtualNetwork: 'vn-2',
        }),
      ],
    });

    await waitFor(() =>
      expect(securityGroupToggle().closest('.pf-v6-c-menu-toggle')).not.toHaveClass(
        'pf-m-disabled',
      ),
    );
    await user.click(securityGroupControl());
    expect(await screen.findByRole('option', { name: 'team-a-group' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'tenant-default-group' })).toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'team-b-group' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'pending-group' })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'other-network-group' })).not.toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: 'team-b-group' }));
    expect(selectedGroups()).toHaveTextContent('[{"id":"sg-b","name":"team-b-group"}]');
  });
});
