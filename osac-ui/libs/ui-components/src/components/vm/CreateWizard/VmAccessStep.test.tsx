import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { act, screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { GuestOSFamily, type Secret, SecretSchema, SecretType, Secrets } from '@osac/types';

import { type ComputeInstanceWizardValues, createEmptyComputeInstanceValues } from './fields';
import VmAccessStep from './VmAccessStep';
import { wrapWithAuthInterceptor } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const linuxSecret = create(SecretSchema, {
  id: 'linux-id',
  metadata: { name: 'linux-init', project: 'project-a' },
  type: SecretType.USER_DATA,
});
const windowsSecret = create(SecretSchema, {
  id: 'windows-id',
  metadata: { name: 'windows-init', project: 'project-a' },
  type: SecretType.WINDOWS_USER_DATA,
});
const otherProjectSecret = create(SecretSchema, {
  id: 'other-project-id',
  metadata: { name: 'other-project-init', project: 'project-b' },
  type: SecretType.WINDOWS_USER_DATA,
});

const accessValues = () => {
  const values = createEmptyComputeInstanceValues();
  values.metadata.project = 'project-a';
  values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_LINUX;
  values.spec.userData.value = { source: 'secret', secret: '', inline: '' };
  return values;
};

const accessTransport = (
  listSecrets?: (filter: string | undefined) => { items: Secret[] } | Promise<{ items: Secret[] }>,
) =>
  wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(Secrets, {
        list: ({ filter }) => {
          if (listSecrets) {
            return listSecrets(filter);
          }
          const project = /this\.metadata\.project == "([^"]*)"/.exec(filter ?? '')?.[1];
          const type = /this\.type == (\d+)/.exec(filter ?? '')?.[1];
          return {
            items: [linuxSecret, windowsSecret, otherProjectSecret].filter(
              (secret) =>
                (project === undefined || secret.metadata?.project === project) &&
                (type === undefined || secret.type === Number(type)),
            ),
          };
        },
      });
    }),
  );

const renderAccess = (initialValues: ComputeInstanceWizardValues, transport = accessTransport()) =>
  renderWithProviders(
    <Formik initialValues={initialValues} onSubmit={() => undefined}>
      {({ values, setFieldValue }) => (
        <>
          <button
            onClick={() =>
              void setFieldValue('spec.guestOsFamily', GuestOSFamily.GUEST_OS_FAMILY_WINDOWS)
            }
          >
            Use Windows family
          </button>
          <output aria-label="Selected Secret">{values.spec.userData.value.secret}</output>
          <VmAccessStep />
        </>
      )}
    </Formik>,
    { transport },
  );

const picker = () => {
  const element = document.getElementById('spec-userData-value-secret');
  if (!element) {
    throw new Error('User-data Secret picker not found');
  }
  return element;
};

describe('VM access user-data secrets', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Sysprep', 'windows-init', 'linux-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Cloud-init', 'linux-init', 'windows-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, 'Cloud-init', 'linux-init', 'windows-init'],
    [undefined, 'Sysprep', 'windows-init', 'linux-init'],
  ] as const)(
    'uses the existing family %s presentation to filter Secrets by project and type',
    async (family, heading, offered, excluded) => {
      const values = accessValues();
      values.spec.guestOsFamily = family;
      const { user } = renderAccess(values);
      expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument();
      await waitFor(() => expect(picker()).toBeEnabled());
      await user.click(picker());
      expect(screen.getByRole('option', { name: offered })).toBeInTheDocument();
      expect(screen.queryByRole('option', { name: excluded })).not.toBeInTheDocument();
      expect(screen.queryByRole('option', { name: 'other-project-init' })).not.toBeInTheDocument();
    },
  );

  it('updates options on a form-family change and lets the user replace a retained reference', async () => {
    const { user } = renderAccess(accessValues());
    await waitFor(() => expect(picker()).toBeEnabled());
    await user.click(picker());
    await user.click(screen.getByRole('option', { name: 'linux-init' }));
    await user.click(screen.getByRole('button', { name: 'Use Windows family' }));
    await waitFor(() => expect(picker()).toBeEnabled());
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
    await user.click(picker());
    expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('option', { name: 'windows-init' }));
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
  });

  it('does not offer a loaded list from the old family while the new Secret list loads', async () => {
    let resolveLinux: (value: { items: Secret[] }) => void = () => undefined;
    let resolveWindows: (value: { items: Secret[] }) => void = () => undefined;
    let linuxStarted = false;
    let windowsStarted = false;
    const { user } = renderAccess(
      accessValues(),
      accessTransport((filter) => {
        if (filter?.endsWith(`this.type == ${SecretType.WINDOWS_USER_DATA}`)) {
          windowsStarted = true;
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveWindows = resolve;
          });
        }
        if (filter?.endsWith(`this.type == ${SecretType.USER_DATA}`)) {
          linuxStarted = true;
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveLinux = resolve;
          });
        }
        return { items: [] };
      }),
    );
    await waitFor(() => expect(linuxStarted).toBe(true));
    await act(() => Promise.resolve(resolveLinux({ items: [linuxSecret] })));
    await waitFor(() => expect(picker()).toBeEnabled());
    await user.click(picker());
    expect(screen.getByRole('option', { name: 'linux-init' })).toBeInTheDocument();
    await user.click(picker());
    await user.click(screen.getByRole('button', { name: 'Use Windows family' }));
    await waitFor(() => expect(windowsStarted).toBe(true));
    expect(picker()).toBeDisabled();
    await act(() => Promise.resolve(resolveWindows({ items: [windowsSecret] })));
    await waitFor(() => expect(picker()).toBeEnabled());
    await user.click(picker());
    expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
  });
});
