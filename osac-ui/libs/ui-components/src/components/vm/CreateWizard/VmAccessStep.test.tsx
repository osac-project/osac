import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect';
import { QueryClient, onlineManager } from '@tanstack/react-query';
import { act, screen, waitFor } from '@testing-library/react';
import { Formik } from 'formik';
import { describe, expect, it, vi } from 'vitest';

import {
  type DiskImage,
  DiskImageSchema,
  DiskImages,
  GuestOSFamily,
  type Secret,
  SecretSchema,
  SecretType,
  Secrets,
} from '@osac/types';

import { type ComputeInstanceWizardValues, createEmptyComputeInstanceValues } from './fields';
import VmAccessStep from './VmAccessStep';
import { wrapWithAuthInterceptor } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const linuxImage = create(DiskImageSchema, {
  id: 'linux-image',
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
});
const windowsImage = create(DiskImageSchema, {
  id: 'windows-image',
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
});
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
  values.spec.diskImage.value = { id: linuxImage.id, name: 'Linux' };
  values.spec.userData.value = { source: 'secret', secret, inline: '' };
  return values;
};

const accessTransport = ({
  images = [linuxImage, windowsImage],
  secrets = [linuxSecret, windowsSecret],
  getImage,
  listSecrets,
}: {
  images?: DiskImage[];
  secrets?: Secret[];
  getImage?: (id: string) => { object?: DiskImage } | Promise<{ object?: DiskImage }>;
  listSecrets?: (filter: string | undefined) => { items: Secret[] } | Promise<{ items: Secret[] }>;
} = {}) =>
  wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(DiskImages, {
        get: ({ id }) => getImage?.(id) ?? { object: images.find((image) => image.id === id) },
      });
      router.service(Secrets, {
        list: ({ filter }) => {
          if (listSecrets) {
            return listSecrets(filter);
          }
          const tenant = /this\.metadata\.tenant == "([^"]*)"/.exec(filter ?? '')?.[1];
          const project = /this\.metadata\.project == "([^"]*)"/.exec(filter ?? '')?.[1];
          const name = /this\.metadata\.name == "([^"]*)"/.exec(filter ?? '')?.[1];
          const type = /this\.type == (\d+)/.exec(filter ?? '')?.[1];
          return {
            items: secrets.filter(
              (secret) =>
                (tenant === undefined || secret.metadata?.tenant === tenant) &&
                (project === undefined || secret.metadata?.project === project) &&
                (name === undefined || secret.metadata?.name === name) &&
                (type === undefined || secret.type === Number(type)),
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
      {({ values, setFieldValue, dirty }) => (
        <>
          <button onClick={() => setVisible(!visible)}>
            {visible ? 'Leave Access' : 'Return to Access'}
          </button>
          <button
            onClick={() =>
              void setFieldValue('spec.diskImage.value', { id: windowsImage.id, name: 'Windows' })
            }
          >
            Choose Windows image
          </button>
          <output aria-label="Selected SSH key">{values.spec.sshKey.value}</output>
          <output aria-label="Selected Secret">{values.spec.userData.value.secret}</output>
          <output aria-label="Form state">{dirty ? 'Changed' : 'Unchanged'}</output>
          {visible && <VmAccessStep />}
        </>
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
    [undefined, SecretType.USER_DATA, 'Cloud-init'],
  ] as const)(
    'uses the resolved image family %s for the project Secret filter',
    async (family, expectedType, heading) => {
      const image = create(DiskImageSchema, { id: linuxImage.id, spec: { guestOsFamily: family } });
      const filters: (string | undefined)[] = [];
      renderAccess(
        accessValues(),
        accessTransport({
          images: [image],
          listSecrets: (filter) => {
            filters.push(filter);
            return { items: [] };
          },
        }),
      );
      await screen.findByRole('heading', { name: heading });
      await waitFor(() =>
        expect(filters).toContain(
          `this.metadata.project == "project-a" && this.type == ${expectedType}`,
        ),
      );
      expect(screen.getByLabelText('Form state')).toHaveTextContent('Unchanged');
    },
  );

  it.each([
    [SecretType.WINDOWS_USER_DATA, 'default-init'],
    [SecretType.USER_DATA, ''],
  ] as const)(
    'checks the actual catalog Secret type %s rather than an earlier family',
    async (type, retained) => {
      const values = accessValues('default-init');
      values.spec.diskImage.value.id = windowsImage.id;
      const shared = create(SecretSchema, {
        id: 'shared-default',
        metadata: { name: 'default-init', tenant: 'shared', project: 'project-a' },
        type: type === SecretType.USER_DATA ? SecretType.WINDOWS_USER_DATA : SecretType.USER_DATA,
      });
      const local = create(SecretSchema, {
        id: 'local-default',
        metadata: { name: 'default-init', tenant: 'tenant-a', project: 'project-a' },
        type,
      });
      const { user } = renderAccess(values, accessTransport({ secrets: [shared, local] }));
      await waitForPicker();
      expect(screen.getByLabelText('Selected Secret').textContent).toBe(retained);
      if (retained) {
        expect(picker()).toHaveTextContent('default-init');
        expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
      } else {
        expect(screen.getByText('User-data secret cleared')).toBeInTheDocument();
        await user.click(screen.getByRole('radio', { name: 'Enter value' }));
        await waitFor(() =>
          expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument(),
        );
      }
    },
  );

  it.each([false, true])(
    'refreshes cached image and selected Secret on Access reentry (offline=%s) without losing the selection',
    async (offline) => {
      let resolveImage: (value: { object: DiskImage }) => void = () => undefined;
      let resolveSecret: (value: { items: Secret[] }) => void = () => undefined;
      let holdChecks = false;
      const checks = vi.fn((filter: string | undefined) => {
        if (filter?.includes('this.metadata.name')) {
          if (holdChecks) {
            return new Promise<{ items: Secret[] }>((resolve) => {
              resolveSecret = resolve;
            });
          }
          return { items: [linuxSecret] };
        }
        return { items: [linuxSecret] };
      });
      const getImage = vi.fn(() =>
        holdChecks
          ? new Promise<{ object: DiskImage }>((resolve) => {
              resolveImage = resolve;
            })
          : { object: linuxImage },
      );
      const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const { user, unmount } = renderWithProviders(
        <AccessHarness initialValues={accessValues('linux-init')} />,
        {
          transport: accessTransport({ getImage, listSecrets: checks }),
          session: { tenantId: 'tenant-a' },
          queryClient,
        },
      );
      await waitForPicker();
      expect(picker()).toHaveTextContent('linux-init');
      holdChecks = true;
      await user.click(screen.getByRole('button', { name: 'Leave Access' }));
      try {
        if (offline) {
          // A stale Windows snapshot conflicts with the retained Linux Secret.
          // The fresh image response below confirms Linux, so it must be kept.
          queryClient.setQueryData([DiskImages.typeName, 'get', { id: linuxImage.id }], {
            object: create(DiskImageSchema, { ...windowsImage, id: linuxImage.id }),
          });
          onlineManager.setOnline(false);
        }
        await user.click(screen.getByRole('button', { name: 'Return to Access' }));
        if (offline) {
          expect(
            queryClient.getQueryState([DiskImages.typeName, 'get', { id: linuxImage.id }])
              ?.fetchStatus,
          ).toBe('paused');
          expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
          expect(picker()).toBeDisabled();
          act(() => onlineManager.setOnline(true));
        }
        await waitFor(() => expect(getImage).toHaveBeenCalledTimes(2));
        expect(
          checks.mock.calls.filter(([filter]) => filter?.includes('this.metadata.name')),
        ).toHaveLength(2);
        expect(picker()).toBeDisabled();
        expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
        expect(picker()).toHaveAccessibleDescription('Checking user-data compatibility…');
        await act(() => Promise.resolve(resolveImage({ object: linuxImage })));
        expect(picker()).toBeDisabled();
        expect(picker()).toHaveAccessibleDescription('Checking user-data compatibility…');
        await act(() => Promise.resolve(resolveSecret({ items: [linuxSecret] })));
        await waitForPicker();
        expect(screen.queryByText('Checking user-data compatibility…')).not.toBeInTheDocument();
        expect(picker()).toHaveTextContent('linux-init');
        expect(screen.getByLabelText('Form state')).toHaveTextContent('Unchanged');
      } finally {
        unmount();
        onlineManager.setOnline(true);
        queryClient.clear();
      }
    },
  );

  it('keeps a cached selection until the current image resolves and confirms incompatibility', async () => {
    let resolveImage: (value: { object: DiskImage }) => void = () => undefined;
    const values = accessValues('linux-init');
    values.spec.sshKey.value = 'linux-ssh';
    const { user } = renderAccess(
      values,
      accessTransport({
        getImage: (id) =>
          id === windowsImage.id
            ? new Promise<{ object: DiskImage }>((resolve) => {
                resolveImage = resolve;
              })
            : { object: linuxImage },
      }),
    );
    await waitForPicker();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    await user.click(screen.getByRole('button', { name: 'Leave Access' }));
    await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
    await user.click(screen.getByRole('button', { name: 'Return to Access' }));
    expect(picker()).toBeDisabled();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    await act(() => Promise.resolve(resolveImage({ object: windowsImage })));
    await waitForPicker();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    const warning = screen.getByText('User-data secret cleared');
    expect(warning.closest('[aria-live]')).toHaveAttribute('aria-live', 'polite');
    expect(
      screen.getByText(
        'The previously selected secret is incompatible with the selected disk image. Select a compatible secret or provide inline user data.',
      ),
    ).toBeInTheDocument();
    await user.click(picker());
    await user.click(await screen.findByRole('option', { name: 'windows-init' }));
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    await waitFor(() =>
      expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument(),
    );
  });

  it('ignores an old image response when a newer image matches the selected Secret', async () => {
    let resolveOldImage: (value: { object: DiskImage }) => void = () => undefined;
    const { user } = renderAccess(
      accessValues('windows-init'),
      accessTransport({
        getImage: (id) =>
          id === linuxImage.id
            ? new Promise<{ object: DiskImage }>((resolve) => {
                resolveOldImage = resolve;
              })
            : { object: windowsImage },
      }),
    );
    expect(picker()).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
    await waitForPicker();
    await act(() => Promise.resolve(resolveOldImage({ object: linuxImage })));
    expect(picker()).toHaveTextContent('windows-init');
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
  });

  it('does not offer old-family options when an earlier Secret list finishes late', async () => {
    let resolveLinux: (value: { items: Secret[] }) => void = () => undefined;
    let resolveWindows: (value: { items: Secret[] }) => void = () => undefined;
    let windowsStarted = false;
    const { user } = renderAccess(
      accessValues(),
      accessTransport({
        listSecrets: (filter) => {
          if (filter?.endsWith(`this.type == ${SecretType.WINDOWS_USER_DATA}`)) {
            windowsStarted = true;
            return new Promise<{ items: Secret[] }>((resolve) => {
              resolveWindows = resolve;
            });
          }
          return new Promise<{ items: Secret[] }>((resolve) => {
            resolveLinux = resolve;
          });
        },
      }),
    );
    await screen.findByRole('heading', { name: 'Cloud-init' });
    await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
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
    'does not check or clear an inactive or %s Secret',
    async (mode) => {
      const values = accessValues('linux-init');
      values.spec.diskImage.value.id = windowsImage.id;
      values.spec.userData.locked = mode === 'locked';
      values.spec.userData.value.source = mode === 'inline' ? 'inline' : 'secret';
      values.spec.userData.value.inline = '<unattend>keep this</unattend>';
      const exactLookup = vi.fn();
      renderAccess(
        values,
        accessTransport({
          listSecrets: (filter) => {
            if (filter?.includes('this.metadata.name')) {
              exactLookup();
            }
            return { items: [linuxSecret] };
          },
        }),
      );
      await screen.findByRole('heading', { name: 'Sysprep' });
      expect(exactLookup).not.toHaveBeenCalled();
      expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
      if (mode === 'inline') {
        expect(screen.getByPlaceholderText('Paste Unattend.xml content')).toHaveValue(
          '<unattend>keep this</unattend>',
        );
      }
    },
  );

  it('allows switching to inline while an active Secret check is still pending', async () => {
    let resolveSecret: (value: { items: Secret[] }) => void = () => undefined;
    const { user } = renderAccess(
      accessValues('linux-init'),
      accessTransport({
        listSecrets: (filter) =>
          filter?.includes('this.metadata.name')
            ? new Promise<{ items: Secret[] }>((resolve) => {
                resolveSecret = resolve;
              })
            : { items: [linuxSecret] },
      }),
    );
    expect(picker()).toBeDisabled();
    await user.click(screen.getByRole('radio', { name: 'Enter value' }));
    const input = await screen.findByPlaceholderText('Add cloud-init configuration');
    await user.type(input, 'keep inline');
    await act(() => Promise.resolve(resolveSecret({ items: [windowsSecret] })));
    expect(input).toHaveValue('keep inline');
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
  });

  it.each(['failed', 'missing'] as const)(
    'preserves a reference after a %s Secret lookup for backend validation',
    async (outcome) => {
      const { user } = renderAccess(
        accessValues('linux-init'),
        accessTransport({
          listSecrets: (filter) => {
            if (filter?.includes('this.metadata.name')) {
              if (outcome === 'failed') {
                throw new ConnectError('Secret lookup failed', Code.Unavailable);
              }
              return { items: [] };
            }
            return { items: [linuxSecret] };
          },
        }),
      );
      await waitForPicker();
      expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
      expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
      if (outcome === 'failed') {
        expect(screen.getByText('Could not check user-data compatibility')).toBeInTheDocument();
        expect(screen.getByText('Secret lookup failed')).toBeInTheDocument();
        await user.click(screen.getByRole('radio', { name: 'Enter value' }));
        expect(screen.getByPlaceholderText('Add cloud-init configuration')).toBeEnabled();
        expect(
          screen.queryByText('Could not check user-data compatibility'),
        ).not.toBeInTheDocument();
        expect(screen.queryByText('Secret lookup failed')).not.toBeInTheDocument();
      } else {
        expect(
          screen.queryByText('Could not check user-data compatibility'),
        ).not.toBeInTheDocument();
      }
    },
  );

  it('preserves input after an image lookup failure and enables the picker after retry', async () => {
    let resolveImage: (value: { object: DiskImage }) => void = () => undefined;
    let imageFailed = false;
    const values = accessValues('windows-init');
    values.spec.diskImage.value.id = windowsImage.id;
    values.spec.sshKey.value = 'keep-ssh';
    const { user } = renderAccess(
      values,
      accessTransport({
        getImage: () => {
          if (!imageFailed) {
            imageFailed = true;
            throw new ConnectError('Image lookup failed', Code.Unavailable);
          }
          return new Promise<{ object: DiskImage }>((resolve) => {
            resolveImage = resolve;
          });
        },
      }),
    );
    await screen.findByText('Image lookup failed');
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('keep-ssh');
    expect(picker()).toBeDisabled();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    await user.click(screen.getByRole('radio', { name: 'Enter value' }));
    expect(screen.getByPlaceholderText('Add cloud-init configuration')).toBeEnabled();
    await user.click(screen.getByRole('radio', { name: 'Select secret' }));
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(picker()).toBeDisabled();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    await act(() => Promise.resolve(resolveImage({ object: windowsImage })));
    await waitForPicker();
    expect(screen.queryByText('Image lookup failed')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    expect(picker()).toHaveTextContent('windows-init');
    await user.click(picker());
    expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
  });
  it('resolves the selected image on Access before enabling its Secret picker', async () => {
    const initialValues = createEmptyComputeInstanceValues();
    initialValues.metadata.project = 'project-a';
    initialValues.spec.diskImage.value = { id: 'windows-image', name: 'Windows' };
    initialValues.spec.userData.value = { source: 'secret', secret: '', inline: '' };
    const image = create(DiskImageSchema, {
      id: 'windows-image',
      spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
    });
    let resolveImage: (value: { object: typeof image }) => void = () => undefined;
    let imageRequested = false;
    const sshSecret = create(SecretSchema, {
      id: 'ssh-id',
      metadata: { name: 'ssh-key', tenant: 'tenant-a', project: 'project-a' },
      type: SecretType.SSH_PUBLIC_KEY,
    });
    const transport = accessTransport({
      secrets: [windowsSecret, sshSecret],
      getImage: () => {
        imageRequested = true;
        return new Promise<{ object: typeof image }>((resolve) => {
          resolveImage = resolve;
        });
      },
    });
    const { user } = renderAccess(initialValues, transport);
    await waitFor(() => expect(imageRequested).toBe(true));
    expect(picker()).toBeDisabled();
    const sshPicker = document.getElementById('spec-sshKey-value');
    if (!sshPicker) {
      throw new Error('SSH picker not found');
    }
    await waitFor(() => expect(sshPicker).toBeEnabled());
    await user.click(sshPicker);
    await user.click(await screen.findByRole('option', { name: 'ssh-key' }));
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('ssh-key');
    await act(() => Promise.resolve(resolveImage({ object: image })));
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('ssh-key');
    expect(screen.queryByText('SSH public key')).not.toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Select a user data secret' })).toBeEnabled(),
    );
    await user.click(screen.getByRole('button', { name: 'Select a user data secret' }));
    expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
  });
});
