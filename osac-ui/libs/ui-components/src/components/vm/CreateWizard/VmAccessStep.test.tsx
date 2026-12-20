import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect';
import { act, screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it } from 'vitest';

import { GuestOSFamily, type Secret, SecretSchema, SecretType, Secrets } from '@osac/types';

import { type ComputeInstanceWizardValues, createEmptyComputeInstanceValues } from './fields';
import VmAccessStep from './VmAccessStep';
import VmUserData from './VmUserData';
import { wrapWithAuthInterceptor } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const linuxSecret = create(SecretSchema, {
  id: 'linux-id',
  metadata: { name: 'linux-init', tenant: 'tenant-a', project: 'project-a' },
  type: SecretType.USER_DATA,
});
const windowsSecret = create(SecretSchema, {
  id: 'windows-id',
  metadata: { name: 'windows-init', tenant: 'tenant-a', project: 'project-a' },
  type: SecretType.WINDOWS_USER_DATA,
});

const accessValues = (secret = '') => {
  const values = createEmptyComputeInstanceValues();
  values.metadata.project = 'project-a';
  values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_LINUX;
  values.spec.userData.value = { source: 'secret', secret, inline: '' };
  return values;
};

const accessTransport = (
  listSecrets?: (filter: string | undefined) => { items: Secret[] } | Promise<{ items: Secret[] }>,
  secrets = [linuxSecret, windowsSecret],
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
          const name = /this\.metadata\.name == "([^"]*)"/.exec(filter ?? '')?.[1];
          const tenant = /this\.metadata\.tenant == "([^"]*)"/.exec(filter ?? '')?.[1];
          return {
            items: secrets.filter(
              (secret) =>
                (project === undefined || secret.metadata?.project === project) &&
                (type === undefined || secret.type === Number(type)) &&
                (name === undefined || secret.metadata?.name === name) &&
                (tenant === undefined || secret.metadata?.tenant === tenant),
            ),
          };
        },
      });
    }),
  );

const AccessHarness = ({ initialValues }: { initialValues: ComputeInstanceWizardValues }) => {
  const [visible, setVisible] = useState(true);
  return (
    <Formik initialValues={initialValues} onSubmit={() => undefined}>
      {({ values, setFieldValue, resetForm }) => (
        <VmUserData initializeFamily={false}>
          {({ isSecretCleared, isCheckingSecret, secretError, imageError }) => (
            <>
              <button onClick={() => setVisible(!visible)}>
                {visible ? 'Leave Access' : 'Return to Access'}
              </button>
              {(
                [
                  [GuestOSFamily.GUEST_OS_FAMILY_LINUX, 'Choose Linux family'],
                  [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, 'Choose unspecified family'],
                  [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Choose Windows family'],
                ] as const
              ).map(([family, label]) => (
                <button
                  key={label}
                  onClick={() => void setFieldValue('spec.guestOsFamily', family)}
                >
                  {label}
                </button>
              ))}
              <button
                onClick={() =>
                  resetForm({
                    values: {
                      ...values,
                      catalogItemReference: { id: 'windows-catalog', name: 'Windows' },
                      spec: {
                        ...values.spec,
                        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
                        userData: {
                          locked: false,
                          value: { source: 'secret', secret: 'windows-init', inline: '' },
                        },
                      },
                    },
                  })
                }
              >
                Use Windows catalog
              </button>
              <output aria-label="Selected SSH key">{values.spec.sshKey.value}</output>
              <output aria-label="Selected Secret">{values.spec.userData.value.secret}</output>
              {visible && (
                <VmAccessStep
                  isSecretCleared={isSecretCleared}
                  isCheckingSecret={isCheckingSecret}
                  secretError={secretError}
                  imageError={imageError}
                />
              )}
            </>
          )}
        </VmUserData>
      )}
    </Formik>
  );
};

const renderAccess = (initialValues = accessValues(), transport = accessTransport()) =>
  renderWithProviders(<AccessHarness initialValues={initialValues} />, {
    transport,
    session: { tenantId: 'tenant-a' },
  });

const picker = () => {
  const element = document.getElementById('spec-userData-value-secret');
  if (!element) {
    throw new Error('User-data Secret picker not found');
  }
  return element;
};

const waitForPicker = async () => {
  await waitFor(() => expect(picker()).toBeEnabled());
};

describe('VM access user-data secrets', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, SecretType.WINDOWS_USER_DATA, 'Sysprep'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, SecretType.USER_DATA, 'Cloud-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, SecretType.USER_DATA, 'Cloud-init'],
  ] as const)(
    'uses form family %s for the project Secret filter',
    async (family, expectedType, heading) => {
      const values = accessValues();
      values.spec.guestOsFamily = family;
      const filters: (string | undefined)[] = [];
      renderAccess(
        values,
        accessTransport((filter) => {
          filters.push(filter);
          return { items: [] };
        }),
      );
      expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument();
      await waitFor(() =>
        expect(filters).toContain(
          `this.metadata.project == "project-a" && this.type == ${expectedType}`,
        ),
      );
      await waitForPicker();
    },
  );

  it.each([
    ['linux-init', ''],
    ['windows-init', 'windows-init'],
  ])('checks the actual type of initial catalog Secret %s', async (secret, retained) => {
    const values = accessValues(secret);
    values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
    renderAccess(values);
    await waitFor(() => {
      const selected = screen.getByLabelText('Selected Secret');
      if (retained) {
        expect(selected).toHaveTextContent(retained);
      } else {
        expect(selected).toBeEmptyDOMElement();
      }
    });
    await waitForPicker();
    expect(Boolean(screen.queryByText('User-data secret cleared'))).toBe(!retained);
  });

  it('disables the Secret picker while the form family is unresolved and leaves inline usable', async () => {
    const values = accessValues('default-init');
    values.spec.guestOsFamily = undefined;
    const { user } = renderAccess(values);
    expect(picker()).toBeDisabled();
    expect(picker()).toHaveAccessibleDescription('Checking disk image…');
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('default-init');
    await user.click(screen.getByRole('radio', { name: 'Enter value' }));
    expect(screen.getByPlaceholderText('Add cloud-init configuration')).toBeEnabled();
    await user.click(screen.getByRole('button', { name: 'Choose Windows family' }));
    expect(screen.getByPlaceholderText('Paste Unattend.xml content')).toBeEnabled();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('default-init');
  });

  it('keeps a compatible Secret when Access is revisited', async () => {
    const { user } = renderAccess(accessValues('linux-init'));
    await waitForPicker();
    await user.click(screen.getByRole('button', { name: 'Leave Access' }));
    await user.click(screen.getByRole('button', { name: 'Return to Access' }));
    await waitForPicker();
    expect(picker()).toHaveTextContent('linux-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
  });

  it.each([
    [
      'Linux to Windows',
      GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      'linux-init',
      'Choose Windows family',
      '',
    ],
    [
      'Windows to Linux',
      GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
      'windows-init',
      'Choose Linux family',
      '',
    ],
    [
      'Unspecified to Linux',
      GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED,
      'linux-init',
      'Choose Linux family',
      'linux-init',
    ],
    [
      'Linux to Unspecified',
      GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      'linux-init',
      'Choose unspecified family',
      'linux-init',
    ],
  ] as const)(
    'handles the retained Secret when switching %s outside Access',
    async (_label, family, secret, action, retained) => {
      const values = accessValues(secret);
      values.spec.guestOsFamily = family;
      values.spec.sshKey.value = 'keep-ssh';
      const { user } = renderAccess(values);
      await waitForPicker();
      await user.click(screen.getByRole('button', { name: 'Leave Access' }));
      await user.click(screen.getByRole('button', { name: action }));
      await user.click(screen.getByRole('button', { name: 'Return to Access' }));
      await waitForPicker();
      expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('keep-ssh');
      if (retained) {
        expect(picker()).toHaveTextContent(retained);
        expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
      } else {
        expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
        const warning = screen.getByText('User-data secret cleared');
        expect(warning.closest('[aria-live]')).toHaveAttribute('aria-live', 'polite');
        const replacement =
          family === GuestOSFamily.GUEST_OS_FAMILY_WINDOWS ? 'linux-init' : 'windows-init';
        await user.click(picker());
        await user.click(await screen.findByRole('option', { name: replacement }));
        await waitFor(() =>
          expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument(),
        );
      }
    },
  );

  it('does not offer old-family options when an earlier Secret list finishes late', async () => {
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
    await user.click(screen.getByRole('button', { name: 'Choose Windows family' }));
    await waitFor(() => expect(windowsStarted).toBe(true));
    await act(() => Promise.resolve(resolveLinux({ items: [linuxSecret] })));
    expect(picker()).toBeDisabled();
    await act(() => Promise.resolve(resolveWindows({ items: [windowsSecret] })));
    await waitForPicker();
    await user.click(picker());
    expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
  });

  it.each(['inline', 'locked'] as const)(
    'preserves %s user data when the form family changes',
    async (mode) => {
      const values = accessValues('linux-init');
      values.spec.userData.locked = mode === 'locked';
      values.spec.userData.value.source = mode === 'inline' ? 'inline' : 'secret';
      values.spec.userData.value.inline = '<unattend>keep this</unattend>';
      const { user } = renderAccess(values);
      await user.click(screen.getByRole('button', { name: 'Choose Windows family' }));
      if (mode === 'locked') {
        expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
      } else {
        expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
        expect(screen.getByPlaceholderText('Paste Unattend.xml content')).toHaveValue(
          '<unattend>keep this</unattend>',
        );
        await user.click(screen.getByRole('radio', { name: 'Select secret' }));
        await waitForPicker();
        expect(picker()).toHaveTextContent('Select a user data secret');
        expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
      }
    },
  );

  it('validates the tenant, project, and name match rather than another Secret with the same name', async () => {
    const values = accessValues('windows-init');
    values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
    const shared = create(SecretSchema, {
      id: 'shared',
      metadata: { name: 'windows-init', tenant: '', project: 'project-a' },
      type: SecretType.USER_DATA,
    });
    const otherProject = create(SecretSchema, {
      id: 'other-project',
      metadata: { name: 'windows-init', tenant: 'tenant-a', project: 'project-b' },
      type: SecretType.USER_DATA,
    });
    renderAccess(
      values,
      accessTransport(undefined, [linuxSecret, shared, otherProject, windowsSecret]),
    );
    await waitForPicker();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
  });

  it.each(['failed', 'missing'] as const)(
    'preserves a reference when its metadata lookup is %s',
    async (outcome) => {
      const values = accessValues('linux-init');
      values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
      const { user } = renderAccess(
        values,
        accessTransport((filter) => {
          if (filter?.includes('this.metadata.name')) {
            if (outcome === 'failed') {
              throw new ConnectError('Secret lookup failed', Code.Unavailable);
            }
            return { items: [] };
          }
          return { items: [windowsSecret] };
        }),
      );
      await waitForPicker();
      expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
      expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
      if (outcome === 'failed') {
        expect(screen.getByText('Secret lookup failed')).toBeInTheDocument();
      }
      await user.click(screen.getByRole('radio', { name: 'Enter value' }));
      expect(screen.queryByText('Secret lookup failed')).not.toBeInTheDocument();
      const inline = screen.getByPlaceholderText('Paste Unattend.xml content');
      await user.type(inline, '<unattend/>');
      expect(inline).toHaveValue('<unattend/>');
    },
  );

  it('ignores old Secret metadata while a new catalog default is being checked', async () => {
    let resolveLinux: (response: { items: Secret[] }) => void = () => undefined;
    let resolveWindows: (response: { items: Secret[] }) => void = () => undefined;
    let linuxStarted = false;
    let windowsStarted = false;
    const { user } = renderAccess(
      accessValues('linux-init'),
      accessTransport((filter) => {
        if (filter?.includes('this.metadata.name == "linux-init"')) {
          linuxStarted = true;
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveLinux = resolve;
          });
        }
        if (filter?.includes('this.metadata.name == "windows-init"')) {
          windowsStarted = true;
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveWindows = resolve;
          });
        }
        return { items: [linuxSecret, windowsSecret] };
      }),
    );
    await waitFor(() => expect(linuxStarted).toBe(true));
    expect(picker()).toBeDisabled();
    expect(picker()).toHaveAccessibleDescription('Checking user-data compatibility…');
    await user.click(screen.getByRole('button', { name: 'Use Windows catalog' }));
    await waitFor(() => expect(windowsStarted).toBe(true));
    await act(() => Promise.resolve(resolveLinux({ items: [linuxSecret] })));
    expect(picker()).toBeDisabled();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    await act(() => Promise.resolve(resolveWindows({ items: [windowsSecret] })));
    await waitForPicker();
    expect(picker()).toHaveTextContent('windows-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
  });

  it('keeps inline input independent of a pending Secret check', async () => {
    let resolveSecret: (response: { items: Secret[] }) => void = () => undefined;
    let lookupStarted = false;
    const values = accessValues('linux-init');
    values.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
    const { user } = renderAccess(
      values,
      accessTransport((filter) => {
        if (filter?.includes('this.metadata.name')) {
          lookupStarted = true;
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveSecret = resolve;
          });
        }
        return { items: [windowsSecret] };
      }),
    );
    await waitFor(() => expect(lookupStarted).toBe(true));
    expect(picker()).toBeDisabled();
    await user.click(screen.getByRole('radio', { name: 'Enter value' }));
    const inline = screen.getByPlaceholderText('Paste Unattend.xml content');
    await user.type(inline, '<unattend/>');
    await act(() => Promise.resolve(resolveSecret({ items: [linuxSecret] })));
    expect(inline).toHaveValue('<unattend/>');
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
  });

  it('uses the Configuration family for SSH visibility even when the selected image differs', async () => {
    const values = accessValues();
    values.spec.diskImage.value = { id: 'windows-image', name: 'Windows' };
    values.spec.sshKey.value = 'keep-ssh';
    const { user } = renderAccess(values);
    expect(document.getElementById('spec-sshKey-value')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Choose Windows family' }));
    expect(document.getElementById('spec-sshKey-value')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('keep-ssh');
  });
});
