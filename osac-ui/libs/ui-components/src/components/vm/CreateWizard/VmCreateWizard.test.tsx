import { Link, useLocation } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport, createRouterTransport } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { act, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ComputeInstanceCatalogItemFieldsSchema,
  ComputeInstanceCatalogItemSchema,
  ComputeInstanceRunStrategy,
  type ComputeInstancesCreateRequest,
  ComputeInstancesCreateResponseSchema,
  DiskImageLifecycle,
  DiskImageReferenceSchema,
  DiskImageSchema,
  DiskImages,
  GuestOSFamily,
  SecretSchema,
  SecretType,
  Secrets,
} from '@osac/types';

import VmCreateWizard from './VmCreateWizard';
import {
  createMockConnectTransport,
  wrapWithAuthInterceptor,
} from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const INSTANCE_TYPE_ID = 'it-standard-4-8';
const DISK_IMAGE_ID = 'disk-image-rhel-9';
const STORAGE_TIER_ID = 'tier-fast';
const vmDiskImage = create(DiskImageSchema, {
  id: DISK_IMAGE_ID,
  spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
});

// Every governed field is locked with a valid default value, so the only user
// input required to reach Review is the resource name on the General step —
// this exercises the full wizard shell (catalog selection, step navigation,
// submission, and error handling) without duplicating the per-field coverage
// already in the individual step tests.
const vmCatalogItem = create(ComputeInstanceCatalogItemSchema, {
  id: 'catalog-vm-1',
  metadata: { name: 'catalog-vm-1' },
  title: 'RHEL 9 small VM',
  description: 'A small RHEL 9 compute instance',
  published: true,
  fields: {
    runStrategy: {
      behavior: {
        case: 'locked',
        value: ComputeInstanceRunStrategy.COMPUTE_INSTANCE_RUN_STRATEGY_HALTED,
      },
    },
    instanceType: {
      behavior: { case: 'locked', value: { id: INSTANCE_TYPE_ID, name: 'standard-4-8' } },
    },
    diskImage: {
      behavior: { case: 'locked', value: { id: DISK_IMAGE_ID, name: 'rhel-9' } },
    },
    bootDisk: {
      sizeGib: { behavior: { case: 'locked', value: 20 } },
      storageTier: {
        behavior: { case: 'locked', value: { id: STORAGE_TIER_ID, name: 'fast' } },
      },
    },
  },
});

const unpublishedVmCatalogItem = create(ComputeInstanceCatalogItemSchema, {
  id: 'catalog-vm-draft',
  metadata: { name: 'catalog-vm-draft' },
  title: 'Draft VM offering',
  published: false,
});

const renderWizard = (onClosed = vi.fn()) =>
  renderWithProviders(<VmCreateWizard onClosed={onClosed} />, {
    apiFixtures: { catalogItems: [vmCatalogItem], diskImages: [vmDiskImage] },
    session: { role: 'tenant-user' },
  });

// The catalog card's selectable radio input does not currently expose an
// accessible name (see CatalogItemCard's selectableActionAriaLabel), so it is
// located by the id PatternFly derives from the catalog item id instead.
const clickCatalogItemCard = async (user: ReturnType<typeof renderWizard>['user']) => {
  await screen.findByText('catalog-vm-1');
  const radio = document.getElementById('selectedCatalogItem-catalog-vm-1');
  if (!radio) {
    throw new Error('Catalog item radio input not found');
  }
  await user.click(radio);
};

const selectCatalogItemAndFillName = async (
  user: ReturnType<typeof renderWizard>['user'],
  name: string,
) => {
  await clickCatalogItemCard(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await user.type(await screen.findByRole('textbox', { name: 'Name' }), name);
};

const advanceThroughRemainingSteps = async (user: ReturnType<typeof renderWizard>['user']) => {
  // Configuration through Access: governed fields are locked with catalog defaults,
  // so Next can be clicked without further input.
  for (let step = 0; step < 5; step += 1) {
    await user.click(await screen.findByRole('button', { name: 'Next' }));
  }
  await waitFor(() => {
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument();
  });
};

describe('VmCreateWizard', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('starts on General without a catalog step for catalog launches', async () => {
    renderWithProviders(<VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem], diskImages: [vmDiskImage] },
      session: { role: 'tenant-user' },
    });

    expect(await screen.findByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Catalog item' })).not.toBeInTheDocument();
  });

  it('submits the catalog-governed payload and navigates to the new VM on success', async () => {
    const onComputeInstanceCreate = vi.fn(
      (req: { object?: { metadata?: unknown; spec?: unknown } }) => ({
        object: { id: 'vm-new-1', metadata: req.object?.metadata, spec: req.object?.spec },
      }),
    );
    const { user } = renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem], diskImages: [vmDiskImage] },
      transportOverrides: { onComputeInstanceCreate: onComputeInstanceCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-vm');
    await advanceThroughRemainingSteps(user);

    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1);
    });
    const request = onComputeInstanceCreate.mock.calls[0][0];
    expect(request.object?.metadata).toMatchObject({ name: 'my-vm' });
    expect(request.object?.spec).toMatchObject({
      catalogItem: { id: 'catalog-vm-1' },
    });
    // Locked fields are governed entirely by the catalog item and must not be
    // re-sent by the client.
    expect(request.object?.spec).not.toHaveProperty('instanceType');
    expect(request.object?.spec).not.toHaveProperty('diskImage');
    expect(request.object?.spec).not.toHaveProperty('bootDisk');
    expect(request.object?.spec).not.toHaveProperty('runStrategy');

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/vms/vm-new-1');
    });
  });

  it('shows a submission error on the review step without navigating away', async () => {
    const { user } = renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem], diskImages: [vmDiskImage] },
      transportOverrides: {
        onComputeInstanceCreate: () => {
          throw new ConnectError('Instance type is at capacity', Code.ResourceExhausted);
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-vm');
    await advanceThroughRemainingSteps(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Instance type is at capacity')).toBeInTheDocument();
    });
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('calls onClosed when Cancel is clicked', async () => {
    const onClosed = vi.fn();
    const { user } = renderWizard(onClosed);

    await user.click(await screen.findByRole('button', { name: 'Cancel' }));

    expect(onClosed).toHaveBeenCalledTimes(1);
  });

  it('blocks Next on the catalog step until a catalog item is selected', async () => {
    const { user } = renderWizard();

    await screen.findByText('catalog-vm-1');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('Fix the highlighted errors before continuing.')).toBeInTheDocument();
  });

  it('hides unpublished catalog items from tenant users on the catalog step', async () => {
    renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem, unpublishedVmCatalogItem] },
      session: { role: 'tenant-user' },
    });

    await screen.findByText(vmCatalogItem.metadata?.name ?? '');
    expect(
      screen.queryByText(unpublishedVmCatalogItem.metadata?.name ?? ''),
    ).not.toBeInTheDocument();
  });

  it('does not mark General dirty by resolving cached catalog image metadata', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    queryClient.setQueryData([DiskImages.typeName, 'get', { id: DISK_IMAGE_ID }], {
      object: vmDiskImage,
    });
    const CurrentPath = () => <output aria-label="Current path">{useLocation().pathname}</output>;
    const { user } = renderWithProviders(
      <>
        <Link to="/elsewhere">Leave wizard</Link>
        <CurrentPath />
        <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />
      </>,
      { queryClient, apiFixtures: { diskImages: [vmDiskImage] } },
    );
    await screen.findByRole('textbox', { name: 'Name' });
    await user.click(screen.getByRole('link', { name: 'Leave wizard' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Current path')).toHaveTextContent('/elsewhere');
  });

  it('preserves a new catalog default when switching to a catalog with another image family', async () => {
    const windowsImage = create(DiskImageSchema, {
      id: 'windows-image',
      spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
    });
    const windowsSecret = create(SecretSchema, {
      id: 'windows-secret',
      metadata: { name: 'windows-init' },
      type: SecretType.WINDOWS_USER_DATA,
    });
    const windowsCatalog = create(ComputeInstanceCatalogItemSchema, {
      id: 'windows-catalog',
      metadata: { name: 'windows-catalog' },
      title: 'Windows VM',
      published: true,
      fields: {
        runStrategy: vmCatalogItem.fields?.runStrategy,
        instanceType: vmCatalogItem.fields?.instanceType,
        bootDisk: vmCatalogItem.fields?.bootDisk,
        diskImage: {
          behavior: { case: 'locked', value: { id: windowsImage.id, name: 'Windows' } },
        },
        userDataSource: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: { source: { case: 'secret', value: { name: 'windows-init' } } },
            },
          },
        },
      },
    });
    const onComputeInstanceCreate = vi.fn((request: ComputeInstancesCreateRequest) =>
      create(ComputeInstancesCreateResponseSchema, {
        object: { id: 'windows-vm', metadata: request.object?.metadata },
      }),
    );
    const { user } = renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        catalogItems: [vmCatalogItem, windowsCatalog],
        diskImages: [vmDiskImage, windowsImage],
        secrets: [windowsSecret],
      },
      transportOverrides: { onComputeInstanceCreate },
      session: { role: 'tenant-user' },
    });
    await selectCatalogItemAndFillName(user, 'linux-vm');
    await advanceThroughRemainingSteps(user);
    await user.click(screen.getByRole('button', { name: 'Catalog item' }));
    const windowsCard = document.getElementById('selectedCatalogItem-windows-catalog');
    if (!windowsCard) {
      throw new Error('Windows catalog radio input not found');
    }
    await user.click(windowsCard);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'windows-vm');
    await user.click(screen.getByRole('button', { name: 'Access & Initial run' }));
    const secretPicker = await screen.findByRole('button', { name: 'windows-init' });
    await waitFor(() => expect(secretPicker).toBeEnabled());
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(await screen.findByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1));
    expect(
      onComputeInstanceCreate.mock.calls[0][0].object?.spec?.userDataSource?.source,
    ).toMatchObject({
      case: 'secret',
      value: { name: 'windows-init' },
    });
  });

  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, 'Sysprep', SecretType.WINDOWS_USER_DATA],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, 'Cloud-init', SecretType.USER_DATA],
  ] as const)(
    'populates catalog image family %s after leaving Configuration without clearing its default',
    async (family, heading, secretType) => {
      const image = create(DiskImageSchema, { id: DISK_IMAGE_ID, spec: { guestOsFamily: family } });
      const catalog = create(ComputeInstanceCatalogItemSchema, {
        id: vmCatalogItem.id,
        metadata: vmCatalogItem.metadata,
        title: vmCatalogItem.title,
        published: vmCatalogItem.published,
        fields: {
          runStrategy: vmCatalogItem.fields?.runStrategy,
          instanceType: vmCatalogItem.fields?.instanceType,
          bootDisk: vmCatalogItem.fields?.bootDisk,
          diskImage: vmCatalogItem.fields?.diskImage,
          userDataSource: {
            behavior: {
              case: 'editable',
              value: {
                defaultValue: { source: { case: 'secret', value: { name: 'default-init' } } },
              },
            },
          },
        },
      });
      let resolveImage: (value: { object: typeof image }) => void = () => undefined;
      let imageRequested = false;
      const { user } = renderWithProviders(
        <VmCreateWizard catalogItem={catalog} onClosed={vi.fn()} />,
        {
          apiFixtures: {
            diskImages: [image],
            secrets: [
              create(SecretSchema, {
                id: 'default-secret',
                metadata: { name: 'default-init' },
                type: secretType,
              }),
            ],
          },
          transportOverrides: {
            onDiskImageGet: () =>
              new Promise<{ object: typeof image }>((resolve) => {
                imageRequested = true;
                resolveImage = resolve;
              }),
          },
        },
      );
      await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
      await user.click(screen.getByRole('button', { name: 'Next' }));
      await waitFor(() => expect(imageRequested).toBe(true));
      for (let step = 0; step < 3; step += 1) {
        await user.click(screen.getByRole('button', { name: 'Next' }));
      }
      const secretPicker = await screen.findByRole('button', { name: 'default-init' });
      expect(secretPicker).toBeDisabled();
      expect(secretPicker).toHaveAccessibleDescription('Checking disk image…');
      await act(() => Promise.resolve(resolveImage({ object: image })));
      await waitFor(() =>
        expect(screen.getByRole('button', { name: 'default-init' })).toBeEnabled(),
      );
      expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument();
      expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
    },
  );

  it('keeps inline usable after initial image loading fails and recovers the Secret picker on retry', async () => {
    let getCount = 0;
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: {
          diskImages: [vmDiskImage],
          secrets: [
            create(SecretSchema, {
              id: 'linux-secret',
              metadata: { name: 'linux-init' },
              type: SecretType.USER_DATA,
            }),
          ],
        },
        transportOverrides: {
          onDiskImageGet: () => {
            getCount += 1;
            if (getCount === 1) {
              throw new ConnectError('Image lookup failed', Code.Unavailable);
            }
            return { object: vmDiskImage };
          },
        },
      },
    );
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await screen.findByText('Image lookup failed');
    for (let step = 0; step < 3; step += 1) {
      await user.click(screen.getByRole('button', { name: 'Next' }));
    }
    expect(screen.getByText('Image lookup failed')).toBeInTheDocument();
    expect(screen.getByPlaceholderText('Add cloud-init configuration')).toBeEnabled();
    await user.click(screen.getByRole('radio', { name: 'Select secret' }));
    expect(await screen.findByRole('button', { name: 'Select a user data secret' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Select a user data secret' })).toBeEnabled(),
    );
    expect(screen.queryByText('Image lookup failed')).not.toBeInTheDocument();
    expect(getCount).toBe(2);
  });

  it('validates an early image override before catalog hydration and submits a replacement', async () => {
    const initialImage = create(DiskImageSchema, {
      id: DISK_IMAGE_ID,
      metadata: { name: 'default-image' },
      spec: {
        lifecycle: DiskImageLifecycle.AVAILABLE,
        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX,
      },
    });
    const windowsImage = create(DiskImageSchema, {
      id: 'windows-image',
      metadata: { name: 'windows-image' },
      spec: {
        lifecycle: DiskImageLifecycle.AVAILABLE,
        guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
      },
    });
    const catalog = create(ComputeInstanceCatalogItemSchema, {
      ...vmCatalogItem,
      fields: create(ComputeInstanceCatalogItemFieldsSchema, {
        runStrategy: vmCatalogItem.fields?.runStrategy,
        instanceType: vmCatalogItem.fields?.instanceType,
        bootDisk: vmCatalogItem.fields?.bootDisk,
        userDataSource: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: { source: { case: 'secret', value: { name: 'linux-init' } } },
            },
          },
        },
        diskImage: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: create(DiskImageReferenceSchema, {
                id: initialImage.id,
                name: 'default-image',
              }),
            },
          },
        },
      }),
    });
    const secrets = [
      create(SecretSchema, {
        id: 'linux-init-id',
        metadata: { name: 'linux-init', tenant: 'test-tenant', project: '' },
        type: SecretType.USER_DATA,
      }),
      create(SecretSchema, {
        id: 'windows-init-id',
        metadata: { name: 'windows-init', tenant: 'test-tenant', project: '' },
        type: SecretType.WINDOWS_USER_DATA,
      }),
    ];
    let resolveSecret: (response: { items: typeof secrets }) => void = () => undefined;
    const pendingSecret = new Promise<{ items: typeof secrets }>((resolve) => {
      resolveSecret = resolve;
    });
    const secretTransport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(Secrets, {
          list: ({ filter }) => {
            const type = /this\.type == (\d+)/.exec(filter ?? '')?.[1];
            const name = /this\.metadata\.name == "([^"]*)"/.exec(filter ?? '')?.[1];
            const tenant = /this\.metadata\.tenant == "([^"]*)"/.exec(filter ?? '')?.[1];
            const project = /this\.metadata\.project == "([^"]*)"/.exec(filter ?? '')?.[1];
            if (name === 'linux-init') {
              return pendingSecret;
            }
            return {
              items: secrets.filter(
                (secret) =>
                  (type === undefined || secret.type === Number(type)) &&
                  (name === undefined || secret.metadata?.name === name) &&
                  (tenant === undefined || secret.metadata?.tenant === tenant) &&
                  (project === undefined || secret.metadata?.project === project),
              ),
            };
          },
        });
      }),
    );
    const onComputeInstanceCreate = vi.fn((request: ComputeInstancesCreateRequest) =>
      create(ComputeInstancesCreateResponseSchema, {
        object: { id: 'windows-vm', metadata: request.object?.metadata },
      }),
    );
    let resolveInitialImage: (value: { object: typeof initialImage }) => void = () => undefined;
    const getImage = vi.fn(({ id }: { id: string }) => {
      if (id !== initialImage.id) {
        throw new Error('Unexpected image lookup');
      }
      return new Promise<{ object: typeof initialImage }>((resolve) => {
        resolveInitialImage = resolve;
      });
    });
    const baseTransport = createMockConnectTransport(
      { diskImages: [initialImage, windowsImage] },
      { onComputeInstanceCreate, onDiskImageGet: getImage },
    );
    const transport: Transport = {
      ...baseTransport,
      unary: (method, signal, timeoutMs, header, input, contextValues) =>
        (method.parent.typeName === Secrets.typeName ? secretTransport : baseTransport).unary(
          method,
          signal,
          timeoutMs,
          header,
          input,
          contextValues,
        ),
    };
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={catalog} onClosed={vi.fn()} />,
      {
        transport,
        queryClient: new QueryClient({
          defaultOptions: { queries: { retry: false, staleTime: 0, refetchOnMount: true } },
        }),
      },
    );
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(getImage).toHaveBeenCalledTimes(1));
    await user.click(await screen.findByText('Microsoft Windows'));
    await user.click(screen.getByRole('button', { name: /^Select the image reference/ }));
    await user.click(await screen.findByRole('option', { name: 'windows-image' }));

    for (let step = 0; step < 3; step += 1) {
      await user.click(screen.getByRole('button', { name: 'Next' }));
    }
    const picker = () => {
      const element = document.getElementById('spec-userData-value-secret');
      if (!element) {
        throw new Error('User-data Secret picker not found');
      }
      return element;
    };
    expect(picker()).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('linux-init')).toBeInTheDocument();
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
    await act(() => Promise.resolve(resolveSecret({ items: [secrets[0]] })));
    expect(await screen.findByText('User-data secret cleared')).toBeInTheDocument();
    expect(screen.getByText('Not configured')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeEnabled();
    await user.click(screen.getByRole('button', { name: 'Back' }));
    await waitFor(() => expect(picker()).toBeEnabled());
    expect(getImage.mock.calls.map(([request]) => request.id)).toEqual([initialImage.id]);
    expect(picker()).toHaveTextContent('Select a user data secret');
    expect(screen.getByText('User-data secret cleared')).toBeInTheDocument();
    await user.click(picker());
    expect(screen.queryByRole('option', { name: 'linux-init' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('option', { name: 'windows-init' }));
    await waitFor(() => expect(picker()).toBeEnabled());
    await act(() => Promise.resolve(resolveInitialImage({ object: initialImage })));
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    expect(picker()).toHaveTextContent('windows-init');
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.queryByText('User-data secret cleared')).not.toBeInTheDocument();
    await user.click(await screen.findByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1));
    expect(onComputeInstanceCreate.mock.calls[0][0].object?.spec?.diskImage?.id).toBe(
      'windows-image',
    );
    expect(
      onComputeInstanceCreate.mock.calls[0][0].object?.spec?.userDataSource?.source,
    ).toMatchObject({ case: 'secret', value: { name: 'windows-init' } });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/vms/windows-vm'));
  });
});
