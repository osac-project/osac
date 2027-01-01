import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Formik, type FormikTouched, useFormikContext } from 'formik';
import { describe, expect, it } from 'vitest';

import { type Project, ProjectState } from '@osac/types';

import { type ComputeInstanceWizardValues } from './fields';
import { createEmptyComputeInstanceValues } from './payload';
import VmGeneralStep from './VmGeneralStep';
import { renderWithProviders } from '../../../test-utils/TestProviders';
import { provisioningFieldValue } from '../../ProvisioningWizard/fields/provisioningFieldValue';

const makeProject = (id: string, name: string): Project =>
  ({
    id,
    metadata: { name, project: '' },
    spec: { title: name },
    status: { state: ProjectState.ACTIVE },
  }) as Project;

const projects = [makeProject('p-a', 'project-a'), makeProject('p-b', 'project-b')];

const filledAttachment = (locked = false) =>
  provisioningFieldValue(
    {
      useDefaultNetwork: false,
      virtualNetwork: { id: 'vn-1', name: 'vn-prod' },
      subnet: { id: 'subnet-1', name: 'subnet-a' },
      securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
    },
    locked,
  );

// Formik stores booleans at full field paths even for object and array
// values; the recursive FormikTouched type cannot express that directly.
const initialTouched = {
  spec: {
    networking: {
      networkAttachment: { value: { virtualNetwork: true, subnet: true, securityGroups: true } },
    },
  },
} as unknown as FormikTouched<ComputeInstanceWizardValues>;

const ValuesReadout = () => {
  const { values, touched } = useFormikContext<ComputeInstanceWizardValues>();
  return (
    <>
      <output aria-label="ssh-key">{values.spec.sshKey.value}</output>
      <output aria-label="user-data-secret">{values.spec.userData.value.secret}</output>
      <output aria-label="attachment">
        {JSON.stringify(values.spec.networking.networkAttachment.value)}
      </output>
      <output aria-label="attachment-touched">
        {JSON.stringify(
          (touched as { spec?: { networking?: { networkAttachment?: { value?: object } } } }).spec
            ?.networking?.networkAttachment?.value ?? {},
        )}
      </output>
    </>
  );
};

const changeProject = async (user: ReturnType<typeof userEvent.setup>) => {
  const projectSelect = await screen.findByLabelText(/^Project/);
  await user.click(projectSelect);
  await user.click(screen.getByRole('option', { name: 'project-b' }));
};

const attachmentValue = () =>
  JSON.parse(screen.getByLabelText('attachment').textContent ?? '{}') as Record<string, unknown>;

const attachmentTouched = () =>
  JSON.parse(screen.getByLabelText('attachment-touched').textContent ?? '{}') as Record<
    string,
    boolean
  >;

describe('VmGeneralStep', () => {
  it('clears unlocked SSH key, user-data secret and network attachment references when the project changes', async () => {
    const { user } = renderWithProviders(
      <Formik
        initialValues={{
          ...createEmptyComputeInstanceValues(),
          metadata: { name: '', project: 'project-a' },
          spec: {
            ...createEmptyComputeInstanceValues().spec,
            sshKey: provisioningFieldValue('ssh-secret-a'),
            userData: provisioningFieldValue({
              source: 'inline',
              inline: '',
              secret: 'userdata-secret-a',
            }),
            networking: {
              ...createEmptyComputeInstanceValues().spec.networking,
              networkAttachment: filledAttachment(),
            },
          },
        }}
        initialTouched={initialTouched}
        onSubmit={() => undefined}
      >
        <>
          <VmGeneralStep />
          <ValuesReadout />
        </>
      </Formik>,
      { apiFixtures: { projects } },
    );

    expect(screen.getByLabelText('ssh-key')).toHaveTextContent('ssh-secret-a');
    expect(screen.getByLabelText('user-data-secret')).toHaveTextContent('userdata-secret-a');
    expect(screen.getByLabelText('attachment')).toHaveTextContent('sg-web');

    await changeProject(user);

    await waitFor(() => {
      expect(screen.getByLabelText('ssh-key')).toHaveTextContent('');
      expect(screen.getByLabelText('user-data-secret')).toHaveTextContent('');
      expect(attachmentValue().virtualNetwork).toEqual({ id: '', name: '' });
      expect(attachmentValue().subnet).toEqual({ id: '', name: '' });
      expect(attachmentValue().securityGroups).toEqual([]);
    });
    // The chain resets to its untouched state, so the required errors stay
    // deferred until the user tries to move on.
    await waitFor(() => {
      expect(attachmentTouched()).toEqual({
        virtualNetwork: false,
        subnet: false,
        securityGroups: false,
      });
    });
  });

  it('keeps a catalog-locked network attachment when the project changes', async () => {
    const { user } = renderWithProviders(
      <Formik
        initialValues={{
          ...createEmptyComputeInstanceValues(),
          metadata: { name: '', project: 'project-a' },
          spec: {
            ...createEmptyComputeInstanceValues().spec,
            networking: {
              ...createEmptyComputeInstanceValues().spec.networking,
              networkAttachment: filledAttachment(true),
            },
          },
        }}
        onSubmit={() => undefined}
      >
        <>
          <VmGeneralStep />
          <ValuesReadout />
        </>
      </Formik>,
      { apiFixtures: { projects } },
    );

    await changeProject(user);

    await waitFor(() => expect(screen.getByLabelText('attachment')).toHaveTextContent('sg-web'));
    expect(attachmentValue().virtualNetwork).toEqual({ id: 'vn-1', name: 'vn-prod' });
  });
});
