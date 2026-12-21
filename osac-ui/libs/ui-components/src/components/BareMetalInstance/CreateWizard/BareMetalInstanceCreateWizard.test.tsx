import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  Architecture,
  BadRequestSchema,
  BareMetalInstanceCatalogItemSchema,
  BareMetalInstanceRunStrategy,
  BareMetalInstanceSecureBootIntention,
  BareMetalInstanceTypeSchema,
  DiskImageLifecycle,
  DiskImageSchema,
} from '@osac/types';

import BareMetalInstanceCreateWizard from './BareMetalInstanceCreateWizard';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const INSTANCE_TYPE_ID = 'bm-type-standard';
const DISK_IMAGE_ID = 'disk-image-rhel-9';

const bareMetalArchitectureFixtures = {
  publicBaremetalInstanceTypes: [
    create(BareMetalInstanceTypeSchema, {
      id: INSTANCE_TYPE_ID,
      metadata: { name: 'standard' },
      spec: {
        hardware: {
          cpu: { architecture: 'amd64', cores: 8, model: 'EPYC', threadsPerCore: 2 },
          memory: { totalGb: 64n, type: 'DDR4' },
          disks: [],
        },
      },
    }),
  ],
  diskImages: [
    create(DiskImageSchema, {
      id: DISK_IMAGE_ID,
      metadata: { name: 'rhel-9' },
      spec: {
        lifecycle: DiskImageLifecycle.AVAILABLE,
        sourceRef: 'quay.io/rhel:latest',
        architecture: [Architecture.AMD64],
      },
    }),
  ],
};

// Every governed field is locked with a valid default value, so the only user
// input required to reach Review is the resource name on the General step —
// this exercises the full wizard shell (catalog selection, step navigation,
// submission, and error handling) without duplicating the per-field coverage
// already in the individual step tests. The locked SSH key satisfies the
// Access step's authentication-method check.
const bareMetalCatalogItem = create(BareMetalInstanceCatalogItemSchema, {
  id: 'catalog-bm-1',
  metadata: { name: 'catalog-bm-1' },
  title: 'Small bare metal host',
  description: 'A small bare metal instance',
  published: true,
  fields: {
    sshKey: {
      behavior: { case: 'locked', value: { name: 'tenant-ssh-key' } },
    },
    runStrategy: { behavior: { case: 'locked', value: BareMetalInstanceRunStrategy.HALTED } },
    userDataSource: {
      behavior: {
        case: 'locked',
        value: { source: { case: 'inline', value: '#cloud-config\nruncmd: []' } },
      },
    },
    instanceType: {
      behavior: { case: 'locked', value: { id: INSTANCE_TYPE_ID, name: 'standard' } },
    },
    diskImage: {
      behavior: { case: 'locked', value: { id: DISK_IMAGE_ID, name: 'rhel-9' } },
    },
  },
});

const bareMetalCatalogItemWithoutAuthentication = create(BareMetalInstanceCatalogItemSchema, {
  id: 'catalog-bm-1',
  metadata: { name: 'catalog-bm-1' },
  title: 'Small bare metal host',
  published: true,
  fields: {
    diskImage: {
      behavior: { case: 'locked', value: { id: DISK_IMAGE_ID, name: 'rhel-9' } },
    },
  },
});

const renderWizard = (onClosed = vi.fn()) =>
  renderWithProviders(<BareMetalInstanceCreateWizard onClosed={onClosed} />, {
    apiFixtures: {
      bareMetalCatalogItems: [bareMetalCatalogItem],
      ...bareMetalArchitectureFixtures,
    },
    session: { role: 'tenant-user' },
  });

// The catalog card's selectable radio input does not currently expose an
// accessible name (see CatalogItemCard's selectableActionAriaLabel), so it is
// located by the id PatternFly derives from the catalog item id instead.
const clickCatalogItemCard = async (user: ReturnType<typeof renderWizard>['user']) => {
  await screen.findByText('catalog-bm-1');
  const radio = document.getElementById('selectedCatalogItem-catalog-bm-1');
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
  // Configuration, Networking, and Access have valid catalog defaults, so
  // Next can be clicked without further input (4 steps: to Review).
  await user.click(await screen.findByRole('button', { name: 'Next' }));
  await waitFor(() => {
    expect(screen.getByLabelText(/^Instance type/)).toBeInTheDocument();
  });
  await waitFor(
    async () => {
      await user.click(screen.getByRole('button', { name: 'Next' }));
      expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeInTheDocument();
    },
    { timeout: 5000 },
  );
  for (let step = 0; step < 2; step += 1) {
    await user.click(await screen.findByRole('button', { name: 'Next' }));
  }
  await waitFor(() => {
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument();
  });
};

describe('BareMetalInstanceCreateWizard', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('starts on General without a catalog step for catalog launches', async () => {
    renderWithProviders(
      <BareMetalInstanceCreateWizard catalogItem={bareMetalCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: {
          bareMetalCatalogItems: [bareMetalCatalogItem],
          ...bareMetalArchitectureFixtures,
        },
        session: { role: 'tenant-user' },
      },
    );

    expect(await screen.findByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Catalog item' })).not.toBeInTheDocument();
  });

  it('submits the catalog-governed payload and navigates to the new instance on success', async () => {
    const onBareMetalInstanceCreate = vi.fn(
      (req: { object?: { metadata?: unknown; spec?: unknown } }) => ({
        object: { id: 'bm-new-1', metadata: req.object?.metadata, spec: req.object?.spec },
      }),
    );
    const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        bareMetalCatalogItems: [bareMetalCatalogItem],
        ...bareMetalArchitectureFixtures,
      },
      transportOverrides: { onBareMetalInstanceCreate: onBareMetalInstanceCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-bmi');
    await advanceThroughRemainingSteps(user);

    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(onBareMetalInstanceCreate).toHaveBeenCalledTimes(1);
    });
    const request = onBareMetalInstanceCreate.mock.calls[0][0];
    expect(request.object?.metadata).toMatchObject({ name: 'my-bmi' });
    expect(request.object?.spec).toMatchObject({
      catalogItem: { id: 'catalog-bm-1' },
      secureBoot: BareMetalInstanceSecureBootIntention.PREFERRED,
    });
    // Locked fields are governed entirely by the catalog item and must not be
    // re-sent by the client.
    expect(request.object?.spec).not.toHaveProperty('instanceType');
    expect(request.object?.spec).not.toHaveProperty('diskImage');
    expect(request.object?.spec).not.toHaveProperty('userData');
    expect(request.object?.spec).not.toHaveProperty('runStrategy');

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/bare-metal/bm-new-1');
    });
  });

  it('shows a submission error on the review step without navigating away', async () => {
    const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        bareMetalCatalogItems: [bareMetalCatalogItem],
        ...bareMetalArchitectureFixtures,
      },
      transportOverrides: {
        onBareMetalInstanceCreate: () => {
          throw new ConnectError('Host type is at capacity', Code.ResourceExhausted);
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-bmi');
    await advanceThroughRemainingSteps(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Host type is at capacity')).toBeInTheDocument();
    });
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('shows every Secure Boot declaration blocker without the opaque error code', async () => {
    const structuredError = new ConnectError(
      'INCOMPATIBLE_SECURE_BOOT_DECLARATIONS',
      Code.InvalidArgument,
      undefined,
      [
        {
          desc: BadRequestSchema,
          value: create(BadRequestSchema, {
            fieldViolations: [
              {
                field: 'spec.instance_type',
                description: 'Instance type does not support Secure Boot',
              },
              {
                field: 'spec.disk_image',
                description: 'Disk image is not Secure Boot compatible',
              },
            ],
          }),
        },
      ],
    );
    const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        bareMetalCatalogItems: [bareMetalCatalogItem],
        ...bareMetalArchitectureFixtures,
      },
      transportOverrides: {
        onBareMetalInstanceCreate: () => {
          throw structuredError;
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-secure-bmi');
    await advanceThroughRemainingSteps(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    expect(
      await screen.findByText('Instance type does not support Secure Boot'),
    ).toBeInTheDocument();
    expect(screen.getByText('Disk image is not Secure Boot compatible')).toBeInTheDocument();
    expect(screen.queryByText('INCOMPATIBLE_SECURE_BOOT_DECLARATIONS')).not.toBeInTheDocument();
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

    await screen.findByText('catalog-bm-1');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('Fix the highlighted errors before continuing.')).toBeInTheDocument();
  });

  it('shows the authentication error on Access before allowing Next', async () => {
    const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { bareMetalCatalogItems: [bareMetalCatalogItemWithoutAuthentication] },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-bmi');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(screen.queryByLabelText(/^SSH public key/)).not.toBeInTheDocument();
    expect(screen.queryByRole('radiogroup', { name: 'User data' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await screen.findByRole('radiogroup', { name: 'User data' });
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const authenticationError = 'Provide either an SSH public key or user data.';
    expect(await screen.findAllByText(authenticationError)).toHaveLength(2);
    expect(screen.getByLabelText(/^SSH public key/)).toHaveAttribute('aria-invalid', 'true');
    const userDataGroup = screen.getByRole('radiogroup', { name: 'User data' });
    expect(within(userDataGroup).getByText(authenticationError)).toBeInTheDocument();

    await user.click(screen.getByRole('radio', { name: 'Select secret' }));
    expect(within(userDataGroup).getByText(authenticationError)).toBeInTheDocument();
  });

  describe('configuration architecture validation', () => {
    const AMD64_TYPE_ID = 'bm-type-amd64';
    const arm64DiskImage = create(DiskImageSchema, {
      id: 'disk-image-arm64',
      metadata: { name: 'rhel-arm64' },
      spec: {
        lifecycle: DiskImageLifecycle.AVAILABLE,
        sourceRef: 'quay.io/rhel:arm64',
        architecture: [Architecture.ARM64],
      },
    });
    const amd64InstanceType = create(BareMetalInstanceTypeSchema, {
      id: AMD64_TYPE_ID,
      metadata: { name: 'amd64-standard' },
      spec: {
        hardware: {
          cpu: { architecture: 'amd64', cores: 8, model: 'EPYC', threadsPerCore: 2 },
          memory: { totalGb: 64n, type: 'DDR4' },
          disks: [],
        },
      },
    });
    const architectureApiFixtures = {
      publicBaremetalInstanceTypes: [
        amd64InstanceType,
        create(BareMetalInstanceTypeSchema, {
          id: 'bm-type-arm64',
          metadata: { name: 'arm64-standard' },
          spec: {
            hardware: {
              cpu: { architecture: 'arm64', cores: 8, model: 'Neoverse', threadsPerCore: 1 },
              memory: { totalGb: 64n, type: 'DDR4' },
              disks: [],
            },
          },
        }),
      ],
      diskImages: [
        create(DiskImageSchema, {
          id: 'disk-image-amd64',
          metadata: { name: 'rhel-amd64' },
          spec: {
            lifecycle: DiskImageLifecycle.AVAILABLE,
            sourceRef: 'quay.io/rhel:amd64',
            architecture: [Architecture.AMD64],
          },
        }),
        arm64DiskImage,
      ],
    };

    const goToConfiguration = async (
      user: ReturnType<typeof renderWizard>['user'],
      catalogId: string,
    ) => {
      await screen.findByText(catalogId);
      const radio = document.getElementById(`selectedCatalogItem-${catalogId}`);
      if (!radio) {
        throw new Error('Catalog item radio input not found');
      }
      await user.click(radio);
      await user.click(screen.getByRole('button', { name: 'Next' }));
      await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'my-bmi');
      await user.click(screen.getByRole('button', { name: 'Next' }));
      await screen.findByLabelText(/^Instance type/);
    };

    it('blocks Next on a type and image mismatch, then proceeds after a compatible image', async () => {
      const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
        id: 'catalog-bm-editable-arch',
        metadata: { name: 'catalog-bm-editable-arch' },
        published: true,
        fields: { diskImage: { behavior: { case: 'editable', value: {} } } },
      });
      const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
        apiFixtures: {
          bareMetalCatalogItems: [catalogItem],
          ...architectureApiFixtures,
        },
        session: { role: 'tenant-user' },
      });

      await goToConfiguration(user, catalogItem.id);
      await user.click(screen.getByRole('button', { name: 'Instance type' }));
      await user.click(screen.getByRole('option', { name: /^amd64-standard$/ }));
      const diskImageToggle = screen.getByRole('button', { name: 'Select the image reference' });
      await waitFor(() => expect(diskImageToggle).toBeEnabled());
      await user.click(diskImageToggle);
      await user.click(screen.getByRole('option', { name: /rhel-amd64/ }));
      await user.click(screen.getByRole('button', { name: 'Instance type' }));
      await user.click(screen.getByRole('option', { name: /^arm64-standard$/ }));
      await user.click(screen.getByRole('button', { name: 'Next' }));

      expect(
        await screen.findByText(
          'Disk image supports amd64, instance type uses arm64. Select a compatible disk image.',
        ),
      ).toBeInTheDocument();
      expect(screen.getByLabelText(/^Instance type/)).toBeInTheDocument();

      await user.click(screen.getByRole('button', { name: 'Select the image reference' }));
      await user.click(screen.getByRole('option', { name: /rhel-arm64/ }));
      await user.click(screen.getByRole('button', { name: 'Next' }));

      await waitFor(() => {
        expect(screen.getByRole('radio', { name: /Tenant default/ })).toBeInTheDocument();
      });
    });

    it('blocks Next while architecture hydrates, then on a mismatch', async () => {
      let releaseInstanceTypeGet!: () => void;
      const instanceTypeGetGate = new Promise<void>((resolve) => {
        releaseInstanceTypeGet = resolve;
      });
      const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
        id: 'catalog-bm-late-arch',
        metadata: { name: 'catalog-bm-late-arch' },
        published: true,
        fields: {
          instanceType: {
            behavior: {
              case: 'locked',
              value: { id: AMD64_TYPE_ID, name: 'amd64-standard' },
            },
          },
          diskImage: {
            behavior: {
              case: 'editable',
              value: { defaultValue: { id: arm64DiskImage.id, name: 'rhel-arm64' } },
            },
          },
        },
      });
      const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
        apiFixtures: {
          bareMetalCatalogItems: [catalogItem],
          ...architectureApiFixtures,
        },
        transportOverrides: {
          onPublicBaremetalInstanceTypeGet: async (req) => {
            if (req.id !== AMD64_TYPE_ID) {
              throw new ConnectError('Instance type not found', Code.NotFound);
            }
            await instanceTypeGetGate;
            return { object: amd64InstanceType };
          },
        },
        session: { role: 'tenant-user' },
      });

      await goToConfiguration(user, catalogItem.id);
      await user.click(screen.getByRole('button', { name: 'Next' }));
      expect(
        await screen.findByText(
          'Instance type and disk image details are still loading. Wait a moment and try again.',
        ),
      ).toBeInTheDocument();

      act(() => {
        releaseInstanceTypeGet();
      });

      const diskImageToggle = await screen.findByRole('button', {
        name: 'Select the image reference',
      });
      await waitFor(() => expect(diskImageToggle).toBeEnabled());
      await user.click(diskImageToggle);
      await user.click(screen.getByRole('option', { name: /rhel-arm64/ }));
      await user.click(screen.getByRole('button', { name: 'Next' }));
      expect(
        await screen.findByText(
          'Disk image supports arm64, instance type uses amd64. Select a compatible disk image.',
        ),
      ).toBeInTheDocument();
    });
  });

  it('requires Access again after returning from Review', async () => {
    const { user } = renderWithProviders(<BareMetalInstanceCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { bareMetalCatalogItems: [bareMetalCatalogItemWithoutAuthentication] },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-bmi');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.type(await screen.findByRole('textbox', { name: 'File upload' }), '#cloud-config');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await screen.findByRole('button', { name: 'Create' });

    await user.click(screen.getByRole('button', { name: 'Access & initial run' }));
    await user.clear(await screen.findByRole('textbox', { name: 'File upload' }));

    expect(screen.getByRole('button', { name: 'Review' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(
      await screen.findAllByText('Provide either an SSH public key or user data.'),
    ).toHaveLength(2);
  });
});
