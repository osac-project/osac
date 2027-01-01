import { create, toJson } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ComputeInstanceCatalogItemSchema,
  ComputeInstanceRunStrategy,
  type ComputeInstancesCreateRequest,
  ComputeInstancesCreateRequestSchema,
  ComputeInstancesCreateResponseSchema,
  DiskImageSchema,
  GuestOSFamily,
  ProjectSchema,
  ProjectState,
  SecretSchema,
  SecretType,
  SecurityGroupSchema,
  SecurityGroupState,
  SubnetSchema,
  SubnetState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import VmCreateWizard from './VmCreateWizard';
import {
  expectResourceSelectEnabled,
  getResourceSelectCombobox,
} from '../../../test-utils/resourceSelect';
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

const wizardProjects = [
  create(ProjectSchema, {
    id: 'project-a',
    metadata: { name: 'project-a', project: '' },
    spec: { title: 'project-a' },
    status: { state: ProjectState.ACTIVE },
  }),
  create(ProjectSchema, {
    id: 'project-b',
    metadata: { name: 'project-b', project: '' },
    spec: { title: 'project-b' },
    status: { state: ProjectState.ACTIVE },
  }),
];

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
    apiFixtures: { catalogItems: [vmCatalogItem] },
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
      apiFixtures: { catalogItems: [vmCatalogItem] },
      session: { role: 'tenant-user' },
    });

    expect(await screen.findByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Catalog item' })).not.toBeInTheDocument();
  });

  it('clears project-scoped networking selections while networking is unmounted', async () => {
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: {
          projects: wizardProjects,
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-prod',
              metadata: { name: 'vn-prod', project: '' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
            create(VirtualNetworkSchema, {
              id: 'vn-project-b',
              metadata: { name: 'vn-project-b', project: 'project-b' },
              spec: { ipv4Cidr: '10.1.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
            create(VirtualNetworkSchema, {
              id: 'vn-project-b-2',
              metadata: { name: 'vn-project-b-2', project: 'project-b' },
              spec: { ipv4Cidr: '10.2.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
          subnets: [
            create(SubnetSchema, {
              id: 'subnet-prod',
              metadata: { name: 'subnet-prod' },
              spec: { virtualNetwork: { id: 'vn-prod' }, ipv4Cidr: '10.0.1.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-web',
              metadata: { name: 'sg-web', project: '' },
              spec: { virtualNetwork: { id: 'vn-prod' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
        session: { role: 'tenant-user' },
      },
    );

    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'networking-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));
    await waitFor(() => expectResourceSelectEnabled(/^Virtual network/));
    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(await screen.findByRole('option', { name: 'vn-prod' }));
    await waitFor(() => expect(screen.getByText('sg-web')).toBeInTheDocument());

    await user.click(screen.getByRole('button', { name: 'General' }));
    await user.click(await screen.findByLabelText(/^Project/));
    await user.click(screen.getByRole('option', { name: 'project-b' }));
    await user.click(screen.getByRole('button', { name: 'Networking' }));

    await waitFor(() => expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue(''));
    expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('');
    expect(screen.queryByText('sg-web')).not.toBeInTheDocument();
  });

  it('keeps networking selections when the same project is selected again', async () => {
    const projectsWithRoot = [
      create(ProjectSchema, {
        id: 'root-project',
        metadata: { name: '', project: '' },
        spec: { title: '' },
        status: { state: ProjectState.ACTIVE },
      }),
      ...wizardProjects,
    ];
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: {
          projects: projectsWithRoot,
          virtualNetworks: [
            create(VirtualNetworkSchema, {
              id: 'vn-prod',
              metadata: { name: 'vn-prod', project: '' },
              spec: { ipv4Cidr: '10.0.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
            create(VirtualNetworkSchema, {
              id: 'vn-project-b',
              metadata: { name: 'vn-project-b', project: 'project-b' },
              spec: { ipv4Cidr: '10.1.0.0/16' },
              status: { state: VirtualNetworkState.READY },
            }),
          ],
          subnets: [
            create(SubnetSchema, {
              id: 'subnet-prod',
              metadata: { name: 'subnet-prod' },
              spec: { virtualNetwork: { id: 'vn-prod' }, ipv4Cidr: '10.0.1.0/24' },
              status: { state: SubnetState.READY },
            }),
          ],
          securityGroups: [
            create(SecurityGroupSchema, {
              id: 'sg-web',
              metadata: { name: 'sg-web', project: '' },
              spec: { virtualNetwork: { id: 'vn-prod' }, ingress: [], egress: [] },
              status: { state: SecurityGroupState.READY },
            }),
          ],
        },
        session: { role: 'tenant-user' },
      },
    );

    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'networking-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.click(screen.getByRole('radio', { name: /Custom network/ }));
    await waitFor(() => expectResourceSelectEnabled(/^Virtual network/));
    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(await screen.findByRole('option', { name: 'vn-prod' }));
    await waitFor(() => expect(screen.getByText('sg-web')).toBeInTheDocument());

    // Re-selecting the already selected Root project is not a change.
    await user.click(screen.getByRole('button', { name: 'General' }));
    await user.click(await screen.findByLabelText(/^Project/));
    await user.click(screen.getByRole('option', { name: 'Root' }));
    await user.click(screen.getByRole('button', { name: 'Networking' }));

    await waitFor(() =>
      expect(getResourceSelectCombobox(/^Virtual network/)).toHaveValue('vn-prod'),
    );
    expect(getResourceSelectCombobox(/^Subnet/)).toHaveValue('subnet-prod');
    expect(screen.getByText('sg-web')).toBeInTheDocument();
  });

  it('submits the catalog-governed payload and navigates to the new VM on success', async () => {
    const onComputeInstanceCreate = vi.fn(
      (req: { object?: { metadata?: unknown; spec?: unknown } }) => ({
        object: { id: 'vm-new-1', metadata: req.object?.metadata, spec: req.object?.spec },
      }),
    );
    const { user } = renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem] },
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

  it.each([
    { firstSelection: true, review: 'linux-init', expected: { secret: { name: 'linux-init' } } },
    { firstSelection: false, review: 'Not configured', expected: {} },
    { firstSelection: false, review: 'Provided (hidden)', expected: { inline: '<unattend/>' } },
  ])(
    'reviews and submits $review with a Linux catalog default (first selection: $firstSelection)',
    async ({ firstSelection, review, expected }) => {
      const catalogItem = create(ComputeInstanceCatalogItemSchema, {
        id: vmCatalogItem.id,
        metadata: vmCatalogItem.metadata,
        fields: {
          instanceType: vmCatalogItem.fields?.instanceType,
          bootDisk: vmCatalogItem.fields?.bootDisk,
          diskImage: {
            behavior: {
              case: 'editable',
              value: firstSelection ? {} : { defaultValue: { id: DISK_IMAGE_ID, name: 'rhel-9' } },
            },
          },
          userDataSource: {
            behavior: {
              case: 'editable',
              value: {
                defaultValue: { source: { case: 'secret', value: { name: 'linux-init' } } },
              },
            },
          },
        },
      });
      const onComputeInstanceCreate = vi.fn((request: ComputeInstancesCreateRequest) =>
        create(ComputeInstancesCreateResponseSchema, {
          object: { id: 'new-vm', metadata: request.object?.metadata },
        }),
      );
      const { user } = renderWithProviders(
        <VmCreateWizard catalogItem={catalogItem} onClosed={vi.fn()} />,
        {
          apiFixtures: {
            diskImages: [
              create(DiskImageSchema, {
                id: DISK_IMAGE_ID,
                metadata: { name: 'rhel-9' },
                spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_LINUX },
              }),
              create(DiskImageSchema, {
                id: 'windows-image',
                metadata: { name: 'windows' },
                spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
              }),
            ],
          },
          transportOverrides: { onComputeInstanceCreate },
        },
      );
      await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-vm');
      const next = () => user.click(screen.getByRole('button', { name: 'Next' }));
      await next();
      const linux = await screen.findByRole('radio', { name: /^Linux/, checked: !firstSelection });
      await user.click(
        firstSelection ? linux : screen.getByRole('radio', { name: 'Microsoft Windows' }),
      );
      const picker = screen.getByRole('button', { name: /^Select the image reference/ });
      await waitFor(() => expect(picker).toBeEnabled());
      await user.click(picker);
      await user.click(screen.getByRole('option', { name: firstSelection ? 'rhel-9' : 'windows' }));
      for (let step = 0; step < 3; step += 1) {
        await next();
      }
      if (expected.inline) {
        await user.type(screen.getByPlaceholderText('Paste Unattend.xml content'), expected.inline);
      }
      await next();
      await screen.findByText(review);
      await user.click(screen.getByRole('button', { name: 'Create' }));
      await waitFor(() => expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1));
      const json = toJson(
        ComputeInstancesCreateRequestSchema,
        onComputeInstanceCreate.mock.calls[0][0],
        {
          useProtoFieldName: true,
        },
      );
      expect(json).toHaveProperty(
        'object.spec.disk_image.id',
        firstSelection ? DISK_IMAGE_ID : 'windows-image',
      );
      expect(json).toHaveProperty('object.spec.user_data_source', expected);
    },
  );

  it('submits a Windows user-data Secret selected through the existing wizard flow', async () => {
    const onComputeInstanceCreate = vi.fn((request: ComputeInstancesCreateRequest) =>
      create(ComputeInstancesCreateResponseSchema, {
        object: { id: 'windows-vm', metadata: request.object?.metadata },
      }),
    );
    const { user } = renderWithProviders(
      <VmCreateWizard catalogItem={vmCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: {
          diskImages: [
            create(DiskImageSchema, {
              id: DISK_IMAGE_ID,
              spec: { guestOsFamily: GuestOSFamily.GUEST_OS_FAMILY_WINDOWS },
            }),
          ],
          secrets: [
            create(SecretSchema, {
              id: 'windows-secret',
              metadata: { name: 'windows-init' },
              type: SecretType.WINDOWS_USER_DATA,
            }),
          ],
        },
        transportOverrides: { onComputeInstanceCreate },
      },
    );
    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'windows-vm');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await screen.findByText('Microsoft Windows');
    for (let step = 0; step < 3; step += 1) {
      await user.click(screen.getByRole('button', { name: 'Next' }));
    }
    expect(screen.getByRole('heading', { name: 'Sysprep' })).toBeInTheDocument();
    await user.click(screen.getByRole('radio', { name: 'Select secret' }));
    const picker = screen.getByRole('button', { name: 'Select a user data secret' });
    await waitFor(() => expect(picker).toBeEnabled());
    await user.click(picker);
    await user.click(screen.getByRole('option', { name: 'windows-init' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('windows-init')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onComputeInstanceCreate).toHaveBeenCalledTimes(1));
    expect(
      onComputeInstanceCreate.mock.calls[0][0].object?.spec?.userDataSource?.source,
    ).toMatchObject({ case: 'secret', value: { name: 'windows-init' } });
    await waitFor(() => expect(mockNavigate).toHaveBeenCalledWith('/vms/windows-vm'));
  });

  it('shows a submission error on the review step without navigating away', async () => {
    const { user } = renderWithProviders(<VmCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { catalogItems: [vmCatalogItem] },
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
