import { create, toJson } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  Architecture,
  type DiskImagesCreateRequest,
  DiskImagesCreateRequestSchema,
  DiskImagesCreateResponseSchema,
  GuestOSFamily,
  SourceType,
} from '@osac/types';
import type { Tenant } from '@osac/types/private';

import DiskImageForm, { DISK_IMAGES_LIST_ROUTE } from './DiskImageForm';
import type { UserRole } from '../../shellTypes';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const makeTenant = (id: string, name: string): Tenant => ({ id, metadata: { name } }) as Tenant;
const minimumSizeLabel = 'Minimum boot volume size (GiB)';

// Flush pending async validation and the React updates it schedules before
// asserting (OSAC-7737 was a race between two such validations).
const flushPendingValidations = () =>
  act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const renderForm = (
  overrides?: MockTransportOverrides,
  tenants: Tenant[] = [],
  role: UserRole = 'tenant-user',
) =>
  renderWithProviders(<DiskImageForm />, {
    transportOverrides: overrides,
    apiFixtures: { tenants },
    session: { role, username: 'testuser', tenantId: 'tenant-1' },
  });

const fillValidForm = async (user: ReturnType<typeof renderForm>['user']) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), 'rhel-9');
  await user.type(
    screen.getByRole('textbox', { name: 'Source reference' }),
    'quay.io/example/rhel:9',
  );
  await user.click(screen.getByRole('button', { name: 'Architecture' }));
  await user.click(screen.getByRole('option', { name: 'amd64' }));
};

describe('DiskImageForm', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('renders the documented create-mode fields', () => {
    renderForm();

    expect(screen.getByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Source reference' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Guest OS family' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Architecture' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: minimumSizeLabel })).toHaveAccessibleDescription(
      'The minimum is fixed after creation.',
    );
    expect(screen.getByText('REGISTRY')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeInTheDocument();
  });

  it('shows a validation error when submitting an empty source reference', async () => {
    const { user } = renderForm();

    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Source reference is required')).toBeInTheDocument();
    });
  });

  it('shows a validation error when submitting with no architecture selected', async () => {
    const { user } = renderForm();

    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'rhel-9');
    await user.type(
      screen.getByRole('textbox', { name: 'Source reference' }),
      'quay.io/example/rhel:9',
    );
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Select at least one architecture')).toBeInTheDocument();
    });
  });

  it('does not mark Architecture invalid immediately after selecting an architecture', async () => {
    const { user } = renderForm();

    await fillValidForm(user);
    await flushPendingValidations();

    expect(screen.queryByText('Select at least one architecture')).not.toBeInTheDocument();
  });

  it('navigates back to the disk image list on cancel', async () => {
    const { user } = renderForm();

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(mockNavigate).toHaveBeenCalledWith(DISK_IMAGES_LIST_ROUTE);
  });

  describe('submission', () => {
    const CREATED_ID = 'disk-image-created-1';

    it('creates the disk image with the expected payload and navigates to its detail page', async () => {
      const onDiskImageCreate = vi.fn((req: DiskImagesCreateRequest) =>
        create(DiskImagesCreateResponseSchema, { object: { ...req.object, id: CREATED_ID } }),
      );
      const { user } = renderForm({ onDiskImageCreate }, [], 'admin');

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(mockNavigate).toHaveBeenCalledWith(`${DISK_IMAGES_LIST_ROUTE}/${CREATED_ID}`);
      });
      const request = onDiskImageCreate.mock.calls[0][0];
      const object = request.object;
      expect(object?.metadata?.name).toBe('rhel-9');
      expect(object?.metadata?.tenant).toBe('');
      expect(object?.spec?.sourceType).toBe(SourceType.REGISTRY);
      expect(object?.spec?.sourceRef).toBe('quay.io/example/rhel:9');
      expect(object?.spec?.architecture).toEqual([Architecture.AMD64]);
      expect(toJson(DiskImagesCreateRequestSchema, request)).not.toHaveProperty(
        'object.spec.minimumBootVolumeSizeGib',
      );
    });

    it.each([30, 2147483647])(
      'includes a minimum of %i GiB in the Create payload',
      async (size) => {
        const onDiskImageCreate = vi.fn((req: DiskImagesCreateRequest) =>
          create(DiskImagesCreateResponseSchema, { object: { ...req.object, id: CREATED_ID } }),
        );
        const { user } = renderForm({ onDiskImageCreate }, [], 'admin');

        await fillValidForm(user);
        await user.type(screen.getByRole('textbox', { name: minimumSizeLabel }), String(size));
        await user.click(screen.getByRole('button', { name: 'Create' }));

        await waitFor(() => {
          expect(mockNavigate).toHaveBeenCalledWith(`${DISK_IMAGES_LIST_ROUTE}/${CREATED_ID}`);
        });
        expect(onDiskImageCreate.mock.calls[0][0].object?.spec?.minimumBootVolumeSizeGib).toBe(
          size,
        );
      },
    );

    it.each([
      ['0', /Must be greater than zero/],
      ['-1', /Must be greater than zero/],
      ['-', /Must be a whole number/],
      ['30.5', /Must be a whole number/],
      ['2147483648', /Must be at most 2147483647/],
    ])('shows a field error and blocks Create for a minimum of %s GiB', async (size, error) => {
      const onDiskImageCreate = vi.fn();
      const { user } = renderForm({ onDiskImageCreate }, [], 'admin');

      await fillValidForm(user);
      const minimum = screen.getByRole('textbox', { name: minimumSizeLabel });
      await user.type(minimum, size);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(minimum).toHaveAccessibleDescription(error);
      });
      expect(minimum).toBeInvalid();
      expect(minimum).toHaveValue(size);
      expect(onDiskImageCreate).not.toHaveBeenCalled();
    });

    it('shows a server rejection that identifies the minimum beside the field', async () => {
      const message = 'spec.minimum_boot_volume_size_gib: minimum size must be greater than zero';
      const { user } = renderForm(
        {
          onDiskImageCreate: () => {
            throw new ConnectError(message, Code.InvalidArgument);
          },
        },
        [],
        'admin',
      );

      await fillValidForm(user);
      const minimum = screen.getByRole('textbox', { name: minimumSizeLabel });
      await user.type(minimum, '30');
      await user.click(screen.getByRole('button', { name: 'Create' }));

      expect(await screen.findByText(message)).toBeInTheDocument();
      expect(minimum).toHaveAccessibleDescription(/minimum_boot_volume_size_gib/);
      expect(minimum).toBeInvalid();
      expect(minimum).toHaveValue('30');
      expect(screen.queryByText('Failed to save disk image')).not.toBeInTheDocument();
      expect(mockNavigate).not.toHaveBeenCalled();
    });

    it('defaults guest OS family to Linux', async () => {
      let captured: Record<string, unknown> | undefined;
      const { user } = renderForm({
        onDiskImageCreate: (req) => {
          captured = req as unknown as Record<string, unknown>;
          return create(DiskImagesCreateResponseSchema, {
            object: { ...req.object, id: CREATED_ID },
          });
        },
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(mockNavigate).toHaveBeenCalledWith(`${DISK_IMAGES_LIST_ROUTE}/${CREATED_ID}`);
      });
      const spec = (captured?.object as { spec?: { guestOsFamily?: GuestOSFamily } })?.spec;
      expect(spec?.guestOsFamily).toBe(GuestOSFamily.GUEST_OS_FAMILY_LINUX);
    });

    it('maps an InvalidArgument mentioning source_ref onto the source reference field, retaining entered values', async () => {
      const { user } = renderForm({
        onDiskImageCreate: () => {
          throw new ConnectError("field 'source_ref' must not be empty", Code.InvalidArgument);
        },
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(screen.getByText("field 'source_ref' must not be empty")).toBeInTheDocument();
      });
      expect(screen.queryByText('Failed to save disk image')).not.toBeInTheDocument();
      expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('rhel-9');
      expect(screen.getByRole('textbox', { name: 'Source reference' })).toHaveValue(
        'quay.io/example/rhel:9',
      );
    });

    it('maps an InvalidArgument mentioning architecture onto the architecture field', async () => {
      const { user } = renderForm({
        onDiskImageCreate: () => {
          throw new ConnectError(
            "field 'architecture' must contain at least one value",
            Code.InvalidArgument,
          );
        },
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(
          screen.getByText("field 'architecture' must contain at least one value"),
        ).toBeInTheDocument();
      });
      expect(screen.queryByText('Failed to save disk image')).not.toBeInTheDocument();
    });

    it('shows an error and does not navigate when the create response is missing an object id', async () => {
      const { user } = renderForm({
        onDiskImageCreate: () => create(DiskImagesCreateResponseSchema, {}),
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(screen.getByText('Failed to save disk image')).toBeInTheDocument();
      });
      expect(screen.getByText('Create response missing disk image id')).toBeInTheDocument();
      expect(mockNavigate).not.toHaveBeenCalled();
    });

    it('falls back to the generic alert for an InvalidArgument that names no known field', async () => {
      const { user } = renderForm({
        onDiskImageCreate: () => {
          throw new ConnectError('request rejected', Code.InvalidArgument);
        },
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(screen.getByText('Failed to save disk image')).toBeInTheDocument();
      });
      expect(screen.getByText('request rejected')).toBeInTheDocument();
    });
  });

  describe('scope control', () => {
    it('is absent for a tenant-user session', () => {
      renderForm();

      expect(screen.queryByRole('button', { name: 'Scope' })).not.toBeInTheDocument();
    });

    it('is absent for a tenant-admin session', () => {
      renderForm(undefined, [], 'tenant-admin');

      expect(screen.queryByRole('button', { name: 'Scope' })).not.toBeInTheDocument();
    });

    it('renders for a provider-admin session, defaulting to Global', () => {
      renderForm(undefined, [makeTenant('tenant-1', 'Tenant One')], 'admin');

      expect(screen.getByRole('button', { name: 'Scope' })).toHaveTextContent('Global');
    });

    it('omits metadata.tenant from the create payload for a non-admin session', async () => {
      let captured: Record<string, unknown> | undefined;
      const { user } = renderForm({
        onDiskImageCreate: (req) => {
          captured = req as unknown as Record<string, unknown>;
          return create(DiskImagesCreateResponseSchema, {
            object: { ...req.object, id: 'disk-image-created-1' },
          });
        },
      });

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(mockNavigate).toHaveBeenCalled();
      });
      const metadata = (captured?.object as { metadata?: { tenant?: string } })?.metadata;
      expect(metadata?.tenant).toBe('');
    });

    it('includes the selected tenant in the create payload for a provider-admin session', async () => {
      let captured: Record<string, unknown> | undefined;
      const { user } = renderForm(
        {
          onDiskImageCreate: (req) => {
            captured = req as unknown as Record<string, unknown>;
            return create(DiskImagesCreateResponseSchema, {
              object: { ...req.object, id: 'disk-image-created-1' },
            });
          },
        },
        [makeTenant('tenant-1', 'Tenant One')],
        'admin',
      );

      await fillValidForm(user);
      await user.click(screen.getByRole('button', { name: 'Scope' }));
      await user.click(screen.getByRole('option', { name: 'Tenant One' }));
      await user.click(screen.getByRole('button', { name: 'Create' }));

      await waitFor(() => {
        expect(mockNavigate).toHaveBeenCalled();
      });
      const metadata = (captured?.object as { metadata?: { tenant?: string } })?.metadata;
      expect(metadata?.tenant).toBe('tenant-1');
    });
  });
});
