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
import VmImageMetadata from './VmImageMetadata';
import { wrapWithAuthInterceptor } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const linuxImage = create(DiskImageSchema, {
  id: 'linux-image',
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
});
const otherLinuxImage = create(DiskImageSchema, {
  id: 'other-linux-image',
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
});
const unspecifiedImage = create(DiskImageSchema, {
  id: 'unspecified-image',
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED },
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
  images = [linuxImage, otherLinuxImage, unspecifiedImage, windowsImage],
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
          const project = /this\.metadata\.project == "([^"]*)"/.exec(filter ?? '')?.[1];
          const type = /this\.type == (\d+)/.exec(filter ?? '')?.[1];
          return {
            items: secrets.filter(
              (secret) =>
                (project === undefined || secret.metadata?.project === project) &&
                (type === undefined || secret.type === Number(type)),
            ),
          };
        },
      });
    }),
  );

const AccessHarness = ({ initialValues }: { initialValues: ComputeInstanceWizardValues }) => {
  const [visible, setVisible] = useState(true);
  const [previousFamily, setPreviousFamily] = useState<GuestOSFamily>();
  return (
    <Formik initialValues={initialValues} onSubmit={() => undefined}>
      {({ values, setFieldValue, dirty }) => (
        <VmImageMetadata previousFamily={previousFamily} onFamilyResolved={setPreviousFamily}>
          {(imageMetadata) => (
            <>
              <button onClick={() => setVisible(!visible)}>
                {visible ? 'Leave Access' : 'Return to Access'}
              </button>
              {(
                [
                  [linuxImage, 'Choose Linux image'],
                  [otherLinuxImage, 'Choose other Linux image'],
                  [unspecifiedImage, 'Choose unspecified image'],
                  [windowsImage, 'Choose Windows image'],
                ] as const
              ).map(([image, label]) => (
                <button
                  key={label}
                  onClick={() =>
                    void setFieldValue('spec.diskImage.value', { id: image.id, name: image.id })
                  }
                >
                  {label}
                </button>
              ))}
              <output aria-label="Resolved image family">{previousFamily}</output>
              <output aria-label="Selected SSH key">{values.spec.sshKey.value}</output>
              <output aria-label="Selected Secret">{values.spec.userData.value.secret}</output>
              <output aria-label="Form state">{dirty ? 'Changed' : 'Unchanged'}</output>
              {visible && <VmAccessStep imageMetadata={imageMetadata} />}
            </>
          )}
        </VmImageMetadata>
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
      const image = create(DiskImageSchema, {
        id: linuxImage.id,
        spec: family === undefined ? undefined : { guestOsFamily: family },
      });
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
      await waitForPicker();
      expect(screen.getByLabelText('Form state')).toHaveTextContent('Unchanged');
    },
  );

  it('preserves the initial catalog Secret on first image-family resolution', async () => {
    const values = accessValues('default-init');
    values.spec.diskImage.value.id = windowsImage.id;
    renderAccess(values);
    await waitForPicker();
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('default-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
  });

  it('keeps the resolved image and selection when Access is revisited without an image change', async () => {
    const getImage = vi.fn(() => ({ object: linuxImage }));
    const { user } = renderAccess(accessValues('linux-init'), accessTransport({ getImage }));
    await waitForPicker();
    expect(picker()).toHaveTextContent('linux-init');
    await user.click(screen.getByRole('button', { name: 'Leave Access' }));
    await user.click(screen.getByRole('button', { name: 'Return to Access' }));
    await waitForPicker();
    expect(getImage).toHaveBeenCalledTimes(1);
    expect(picker()).toHaveTextContent('linux-init');
    expect(screen.getByLabelText('Form state')).toHaveTextContent('Unchanged');
  });

  it('keeps the previous selection disabled while the new image lookup is paused offline', async () => {
    const getImage = vi.fn((id: string) => ({
      object: id === windowsImage.id ? windowsImage : linuxImage,
    }));
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { user, unmount } = renderWithProviders(
      <AccessHarness initialValues={accessValues('linux-init')} />,
      { transport: accessTransport({ getImage }), queryClient },
    );
    await waitForPicker();
    try {
      act(() => onlineManager.setOnline(false));
      await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
      expect(
        queryClient.getQueryState([DiskImages.typeName, 'get', { id: windowsImage.id }])
          ?.fetchStatus,
      ).toBe('paused');
      expect(picker()).toBeDisabled();
      expect(picker()).toHaveAccessibleDescription('Checking disk image…');
      expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
      expect(screen.getByRole('heading', { name: 'Cloud-init' })).toBeInTheDocument();
      act(() => onlineManager.setOnline(true));
      await waitForPicker();
      expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
      expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    } finally {
      unmount();
      onlineManager.setOnline(true);
      queryClient.clear();
    }
  });

  it('clears a retained selection when a different family resolves while Access is unmounted', async () => {
    let resolveImage: (value: { object: DiskImage }) => void = () => undefined;
    let windowsRequested = false;
    const values = accessValues('linux-init');
    values.spec.sshKey.value = 'linux-ssh';
    const { user } = renderAccess(
      values,
      accessTransport({
        getImage: (id) =>
          id === windowsImage.id
            ? new Promise<{ object: DiskImage }>((resolve) => {
                windowsRequested = true;
                resolveImage = resolve;
              })
            : { object: linuxImage },
      }),
    );
    await waitForPicker();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    await user.click(screen.getByRole('button', { name: 'Leave Access' }));
    await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
    await waitFor(() => expect(windowsRequested).toBe(true));
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('linux-init');
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    await act(() => Promise.resolve(resolveImage({ object: windowsImage })));
    await waitFor(() => expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement());
    await user.click(screen.getByRole('button', { name: 'Return to Access' }));
    await waitForPicker();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('linux-ssh');
    expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    const warning = screen.getByText('User-data secret cleared');
    expect(warning.closest('[aria-live]')).toHaveAttribute('aria-live', 'polite');
    expect(
      screen.getByText(
        'The guest OS family changed, so the previously selected user-data secret was cleared. Select a secret or provide inline user data.',
      ),
    ).toBeInTheDocument();
    await user.click(picker());
    await user.click(await screen.findByRole('option', { name: 'windows-init' }));
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    await waitFor(() =>
      expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument(),
    );
  });

  it.each([
    ['Windows to Linux', windowsImage, 'windows-init', 'Choose Linux image', ''],
    ['Linux to Linux', linuxImage, 'linux-init', 'Choose other Linux image', 'linux-init'],
    ['Unspecified to Linux', unspecifiedImage, 'linux-init', 'Choose Linux image', 'linux-init'],
    ['Linux to Unspecified', linuxImage, 'linux-init', 'Choose unspecified image', 'linux-init'],
  ] as const)(
    'handles the retained Secret when switching %s',
    async (_label, initialImage, secret, action, retained) => {
      const values = accessValues(secret);
      values.spec.diskImage.value.id = initialImage.id;
      const { user } = renderAccess(values);
      await waitForPicker();
      await user.click(screen.getByRole('button', { name: 'Leave Access' }));
      await user.click(screen.getByRole('button', { name: action }));
      await user.click(screen.getByRole('button', { name: 'Return to Access' }));
      await waitForPicker();
      if (retained) {
        expect(screen.getByLabelText('Selected Secret')).toHaveTextContent(retained);
        expect(picker()).toHaveTextContent(retained);
        expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
      } else {
        expect(screen.getByLabelText('Selected Secret')).toBeEmptyDOMElement();
        expect(screen.getByText('User-data secret cleared')).toBeInTheDocument();
      }
      await user.click(picker());
      expect(screen.getByRole('option', { name: 'linux-init' })).toBeInTheDocument();
      expect(screen.queryByRole('option', { name: 'windows-init' })).not.toBeInTheDocument();
    },
  );

  it('ignores a stale image response without changing the current family or clearing its Secret', async () => {
    let resolveOldImage: (value: { object: DiskImage }) => void = () => undefined;
    let oldImageRequested = false;
    const { user } = renderAccess(
      accessValues('windows-init'),
      accessTransport({
        getImage: (id) => {
          if (id === linuxImage.id) {
            oldImageRequested = true;
            return new Promise<{ object: DiskImage }>((resolve) => {
              resolveOldImage = resolve;
            });
          }
          return { object: windowsImage };
        },
      }),
    );
    await waitFor(() => expect(oldImageRequested).toBe(true));
    expect(picker()).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
    await waitForPicker();
    await act(() => Promise.resolve(resolveOldImage({ object: linuxImage })));
    expect(picker()).toHaveTextContent('windows-init');
    expect(screen.getByLabelText('Selected Secret')).toHaveTextContent('windows-init');
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
  });

  it('does not offer old-family options when an earlier Secret list finishes late', async () => {
    let resolveLinux: (value: { items: Secret[] }) => void = () => undefined;
    let resolveWindows: (value: { items: Secret[] }) => void = () => undefined;
    let linuxStarted = false;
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
          if (filter?.endsWith(`this.type == ${SecretType.USER_DATA}`)) {
            linuxStarted = true;
            return new Promise<{ items: Secret[] }>((resolve) => {
              resolveLinux = resolve;
            });
          }
          return { items: [] };
        },
      }),
    );
    await waitFor(() => expect(linuxStarted).toBe(true));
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
    'handles an OS family change with %s user data',
    async (mode) => {
      const values = accessValues('linux-init');
      values.spec.userData.locked = mode === 'locked';
      values.spec.userData.value.source = mode === 'inline' ? 'inline' : 'secret';
      values.spec.userData.value.inline = '<unattend>keep this</unattend>';
      const { user } = renderAccess(values);
      await waitFor(() =>
        expect(screen.getByLabelText('Resolved image family')).toHaveTextContent(
          String(GuestOSFamily.GUEST_OS_FAMILY_LINUX),
        ),
      );
      await user.click(screen.getByRole('button', { name: 'Leave Access' }));
      await user.click(screen.getByRole('button', { name: 'Choose Windows image' }));
      await user.click(screen.getByRole('button', { name: 'Return to Access' }));
      await screen.findByRole('heading', { name: 'Sysprep' });
      await waitFor(() => {
        const selected = screen.getByLabelText('Selected Secret');
        if (mode === 'locked') {
          expect(selected).toHaveTextContent('linux-init');
        } else {
          expect(selected).toBeEmptyDOMElement();
        }
      });
      if (mode === 'inline') {
        expect(screen.getByPlaceholderText('Paste Unattend.xml content')).toHaveValue(
          '<unattend>keep this</unattend>',
        );
        await user.click(screen.getByRole('radio', { name: 'Select secret' }));
        await waitForPicker();
        expect(picker()).toHaveTextContent('Select a user data secret');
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
  it('keeps Windows SSH hidden while the user-data picker waits for image resolution', async () => {
    const initialValues = createEmptyComputeInstanceValues();
    initialValues.metadata.project = 'project-a';
    initialValues.spec.guestOsFamily = GuestOSFamily.GUEST_OS_FAMILY_WINDOWS;
    initialValues.spec.sshKey.value = 'keep-ssh';
    initialValues.spec.diskImage.value = { id: 'windows-image', name: 'Windows' };
    initialValues.spec.userData.value = { source: 'secret', secret: '', inline: '' };
    const image = create(DiskImageSchema, {
      id: 'windows-image',
      spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
    });
    let resolveImage: (value: { object: typeof image }) => void = () => undefined;
    let imageRequested = false;
    const transport = accessTransport({
      secrets: [windowsSecret],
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
    expect(document.getElementById('spec-sshKey-value')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('keep-ssh');
    await act(() => Promise.resolve(resolveImage({ object: image })));
    expect(screen.getByLabelText('Selected SSH key')).toHaveTextContent('keep-ssh');
    expect(screen.queryByText('SSH public key')).not.toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Select a user data secret' })).toBeEnabled(),
    );
    await user.click(screen.getByRole('button', { name: 'Select a user data secret' }));
    expect(screen.getByRole('option', { name: 'windows-init' })).toBeInTheDocument();
  });
});
