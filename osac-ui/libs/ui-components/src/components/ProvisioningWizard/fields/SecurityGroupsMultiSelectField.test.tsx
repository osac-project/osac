import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { Formik, useFormikContext } from 'formik';
import { describe, expect, it } from 'vitest';
import * as yup from 'yup';

import { SecurityGroupSchema, SecurityGroupState } from '@osac/types';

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

const TestFormContent = ({ changeProject = 'project-c' }: { changeProject?: string }) => {
  const { values, setFieldValue, submitForm } = useFormikContext<TestValues>();
  return (
    <>
      <SecurityGroupsMultiSelectField
        name="securityGroups"
        virtualNetworkName="virtualNetwork"
        project={values.metadata.project}
        isRequired
      />
      <output aria-label="selected security groups">{JSON.stringify(values.securityGroups)}</output>
      <button type="button" onClick={() => void setFieldValue('metadata.project', changeProject)}>
        Change project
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
  transportOverrides,
  validationSchema,
  showErrors = false,
}: {
  values?: TestValues;
  securityGroups?: ReturnType<typeof makeGroup>[];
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
    { apiFixtures: { securityGroups }, transportOverrides },
  );
};

const selectedGroups = () => screen.getByLabelText('selected security groups');

const securityGroupControl = () => screen.getByLabelText(/^Security groups/);

const securityGroupToggle = () => {
  const control = securityGroupControl();
  return control.closest('.pf-v6-c-menu-toggle') ?? control;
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

  it('auto-selects the sole eligible group and scopes the query to the selected project', async () => {
    const filters: string[] = [];
    renderField({
      securityGroups: [
        makeGroup({ id: 'sg-only', name: 'sole-group', project: 'project-a' }),
        makeGroup({ id: 'sg-pending', name: 'pending-group', project: 'project-a', ready: false }),
        makeGroup({ id: 'sg-other', name: 'other-project', project: 'project-b' }),
      ],
      transportOverrides: {
        onSecurityGroupList: (req) => filters.push((req as { filter?: string }).filter ?? ''),
      },
    });

    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );
    expect(securityGroupToggle()).not.toHaveAttribute('aria-invalid', 'true');
    expect(filters.at(-1)).toContain('this.spec.virtual_network.id == "vn-1"');
    expect(filters.at(-1)).toContain('this.metadata.project == "project-a"');
    expect(filters.at(-1)).toContain(
      'this.metadata.project == "" && this.metadata.labels["osac.openshift.io/default"] == "true"',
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
  });

  it('preserves an existing valid selection instead of replacing it', async () => {
    renderField({
      values: baseValues({
        securityGroups: [{ id: 'sg-b', name: 'team-a-other' }],
      }),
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
    expect(selectedGroups()).toHaveTextContent('[{"id":"sg-b","name":"team-a-other"}]');
  });

  it('does not re-select after the user explicitly clears the sole group', async () => {
    const { user } = renderField({
      securityGroups: [makeGroup({ id: 'sg-only', name: 'sole-group', project: 'project-a' })],
    });

    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent('[{"id":"sg-only","name":"sole-group"}]'),
    );

    await user.click(securityGroupControl());
    await user.click(await screen.findByRole('option', { name: 'sole-group' }));
    await waitFor(() => expect(selectedGroups()).toHaveTextContent('[]'));
    expect(selectedGroups()).toHaveTextContent('[]');
  });

  it('filters options by selected project and tenant default, then reapplies scope on project change', async () => {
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
        makeGroup({ id: 'sg-root', name: 'root-group', project: '' }),
        makeGroup({ id: 'sg-pending', name: 'pending-group', project: 'project-a', ready: false }),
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
    expect(screen.queryByRole('option', { name: 'team-b-group' })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'root-group' })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'pending-group' })).not.toBeInTheDocument();

    await user.click(screen.getByRole('option', { name: 'team-a-group' }));
    expect(selectedGroups()).toHaveTextContent('[{"id":"sg-a","name":"team-a-group"}]');

    await user.click(screen.getByRole('button', { name: 'Change project' }));

    await waitFor(() =>
      expect(selectedGroups()).toHaveTextContent(
        '[{"id":"sg-default","name":"tenant-default-group"}]',
      ),
    );
  });
});
