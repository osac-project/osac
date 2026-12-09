import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { act, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ComputeInstanceCatalogItemSchema,
  ComputeInstanceRunStrategy,
  type ComputeInstancesCreateRequest,
  ComputeInstancesCreateResponseSchema,
  type DiskImage,
  DiskImageLifecycle,
  DiskImageSchema,
  GuestOSFamily,
  SecretSchema,
  SecretType,
  Secrets,
} from '@osac/types';

import VmCreateWizard from './VmCreateWizard';
import { createMockConnectTransport } from '../../../test-utils/createMockConnectTransport';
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
});

describe('VM image metadata navigation guard', () => {
  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, SecretType.WINDOWS_USER_DATA, 'Sysprep'],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, SecretType.USER_DATA, 'Cloud-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED, SecretType.USER_DATA, 'Cloud-init'],
    [undefined, SecretType.USER_DATA, 'Cloud-init'],
  ] as const)(
    'waits for image family %s and preserves the catalog user-data default',
    async (family, secretType, heading) => {
      const image = create(DiskImageSchema, {
        id: DISK_IMAGE_ID,
        ...(family === undefined ? {} : { spec: { guestOsFamily: family } }),
      });
      const catalog = create(ComputeInstanceCatalogItemSchema, {
        id: vmCatalogItem.id,
        metadata: vmCatalogItem.metadata,
        fields: {
          diskImage: vmCatalogItem.fields?.diskImage,
          instanceType: vmCatalogItem.fields?.instanceType,
          bootDisk: vmCatalogItem.fields?.bootDisk,
          userDataSource: {
            behavior: {
              case: 'editable',
              value: {
                defaultValue: {
                  source: { case: 'secret', value: { name: 'default-init' } },
                },
              },
            },
          },
        },
      });
      let resolveImage: (value: { object: DiskImage }) => void = () => undefined;
      const response = new Promise<{ object: DiskImage }>((resolve) => {
        resolveImage = resolve;
      });
      const filters: string[] = [];
      const secret = create(SecretSchema, {
        id: 'default-init-id',
        metadata: { name: 'default-init' },
        type: secretType,
      });
      const transport = createMockConnectTransport(
        { diskImages: [image], secrets: [secret] },
        { onDiskImageGet: () => response },
      );
      const recordingTransport: Transport = {
        ...transport,
        unary: (method, signal, timeoutMs, header, input, contextValues) => {
          if (
            method.parent.typeName === Secrets.typeName &&
            'filter' in input &&
            typeof input.filter === 'string'
          ) {
            filters.push(input.filter);
          }
          return transport.unary(method, signal, timeoutMs, header, input, contextValues);
        },
      };
      const { user } = renderWithProviders(
        <VmCreateWizard catalogItem={catalog} onClosed={vi.fn()} />,
        { transport: recordingTransport },
      );
      await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
      await user.click(screen.getByRole('button', { name: 'Next' }));
      expect(
        await screen.findByRole('radiogroup', { name: 'Select guest operating system' }),
      ).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
      await user.click(screen.getByRole('button', { name: 'Next' }));
      expect(
        screen.getByRole('radiogroup', { name: 'Select guest operating system' }),
      ).toBeInTheDocument();

      await act(() => Promise.resolve(resolveImage({ object: image })));
      await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled());
      // Configuration, Storage and Networking lead to Access.
      for (let step = 0; step < 3; step += 1) {
        await user.click(screen.getByRole('button', { name: 'Next' }));
      }
      expect(await screen.findByRole('heading', { name: heading })).toBeInTheDocument();
      await waitFor(() =>
        expect(filters).toContain(`this.metadata.project == "" && this.type == ${secretType}`),
      );
      expect(await screen.findByRole('button', { name: 'default-init' })).toBeInTheDocument();
    },
  );

  it.each([
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, false, 'secret', undefined],
    [GuestOSFamily.GUEST_OS_FAMILY_LINUX, false, 'secret', 'original-init'],
    [GuestOSFamily.GUEST_OS_FAMILY_WINDOWS, true, 'secret', undefined],
    [
      GuestOSFamily.GUEST_OS_FAMILY_WINDOWS,
      false,
      'inline',
      '<unattend>preserved inline content</unattend>',
    ],
  ] as const)(
    'handles direct image changes to family %s with locked=%s and source=%s',
    async (family, locked, source, expectedSource) => {
      const initialImage = create(DiskImageSchema, {
        id: DISK_IMAGE_ID,
        metadata: { name: 'unspecified-image' },
        spec: { lifecycle: DiskImageLifecycle.AVAILABLE },
      });
      const selectedImage = create(DiskImageSchema, {
        id: 'selected-image',
        metadata: { name: 'selected-image' },
        spec: { lifecycle: DiskImageLifecycle.AVAILABLE, guestOsFamily: family },
      });
      const defaultSource =
        source === 'secret'
          ? { source: { case: 'secret' as const, value: { name: 'original-init' } } }
          : {
              source: {
                case: 'inline' as const,
                value: '<unattend>preserved inline content</unattend>',
              },
            };
      const catalog = create(ComputeInstanceCatalogItemSchema, {
        id: vmCatalogItem.id,
        metadata: vmCatalogItem.metadata,
        fields: {
          instanceType: vmCatalogItem.fields?.instanceType,
          bootDisk: vmCatalogItem.fields?.bootDisk,
          diskImage: {
            behavior: {
              case: 'editable',
              value: { defaultValue: { id: initialImage.id, name: 'unspecified-image' } },
            },
          },
          userDataSource: {
            behavior: locked
              ? { case: 'locked', value: defaultSource }
              : { case: 'editable', value: { defaultValue: defaultSource } },
          },
        },
      });
      const onComputeInstanceCreate = vi.fn((request: ComputeInstancesCreateRequest) =>
        create(ComputeInstancesCreateResponseSchema, {
          object: { id: 'new-vm', spec: request.object?.spec },
        }),
      );
      const { user } = renderWithProviders(
        <VmCreateWizard catalogItem={catalog} onClosed={vi.fn()} />,
        {
          apiFixtures: {
            diskImages: [initialImage, selectedImage],
            secrets: [
              create(SecretSchema, {
                id: 'original-init-id',
                metadata: { name: 'original-init' },
                type: SecretType.USER_DATA,
              }),
              create(SecretSchema, {
                id: 'windows-init-id',
                metadata: { name: 'windows-init' },
                type: SecretType.WINDOWS_USER_DATA,
              }),
            ],
          },
          transportOverrides: { onComputeInstanceCreate },
        },
      );
      await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
      await user.click(screen.getByRole('button', { name: 'Next' }));
      await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled());
      for (let step = 0; step < 3; step += 1) {
        await user.click(screen.getByRole('button', { name: 'Next' }));
      }
      expect(await screen.findByRole('heading', { name: 'Cloud-init' })).toBeInTheDocument();
      for (let step = 0; step < 3; step += 1) {
        await user.click(screen.getByRole('button', { name: 'Back' }));
      }
      await user.click(await screen.findByRole('button', { name: /^Select the image reference/ }));
      await user.click(await screen.findByRole('option', { name: 'selected-image' }));
      await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled());
      for (let step = 0; step < 4; step += 1) {
        await user.click(screen.getByRole('button', { name: 'Next' }));
      }
      await user.click(await screen.findByRole('button', { name: 'Create' }));
      await waitFor(() => expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1));
      const spec = onComputeInstanceCreate.mock.calls[0][0].object?.spec;
      expect(spec?.diskImage?.id).toBe(selectedImage.id);
      if (expectedSource === undefined) {
        expect(spec?.userDataSource).toBeUndefined();
      } else {
        expect(spec?.userDataSource?.source).toMatchObject({
          case: source,
          value: source === 'inline' ? expectedSource : { name: expectedSource },
        });
      }
    },
  );

  it('keeps Next blocked after a lookup error until Retry succeeds', async () => {
    let failLookup = true;
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: { diskImages: [vmDiskImage] },
        transportOverrides: {
          onDiskImageGet: () => {
            if (failLookup) {
              throw new ConnectError('Image lookup failed', Code.Unavailable);
            }
            return { object: vmDiskImage };
          },
        },
      },
    );
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Image lookup failed')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
    failLookup = false;
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled());
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(
      screen.queryByRole('radiogroup', { name: 'Select guest operating system' }),
    ).not.toBeInTheDocument();
  });
});
