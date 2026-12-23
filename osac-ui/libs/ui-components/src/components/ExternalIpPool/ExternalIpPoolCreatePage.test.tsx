import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type ExternalIPPoolsCreateRequest,
  ExternalIPPoolsCreateResponseSchema,
  IPFamily,
  NetworkClassState,
} from '@osac/types/private';

import { ExternalIpPoolCreatePage } from './ExternalIpPoolCreatePage';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { makeNetworkClass } from '../../test-utils/networkClassFixtures';
import { renderWithProviders } from '../../test-utils/TestProviders';

const LIST_PATH = '/admin/infrastructure/external-ip-pools';
const DETAILS_PATH = `${LIST_PATH}/new-external-ip-pool-1`;

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const readyNetworkClass = makeNetworkClass({
  id: 'network-class-1',
  status: { state: NetworkClassState.READY },
});

const renderCreatePage = (overrides?: MockTransportOverrides) =>
  renderWithProviders(<ExternalIpPoolCreatePage />, {
    apiFixtures: { networkClasses: [readyNetworkClass] },
    transportOverrides: overrides,
  });

const fillForm = async (user: UserEvent, name: string, cidr: string) => {
  await user.type(await screen.findByRole('textbox', { name: 'Name' }), name);
  await user.type(screen.getByRole('textbox', { name: 'IPv4 CIDR' }), cidr);
};

describe('ExternalIpPoolCreatePage', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('renders the page title, breadcrumb, and single-page form', async () => {
    renderCreatePage();

    expect(await screen.findByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Create external IP pool' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'External IP pools' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'IPv4 CIDR' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeInTheDocument();
  });

  it('has no wizard chrome: no step sidebar, Next button, or Review screen', async () => {
    renderCreatePage();

    await screen.findByRole('textbox', { name: 'Name' });
    expect(screen.queryByRole('button', { name: 'External IP pool' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Review' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Next' })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Review' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add CIDR' })).not.toBeInTheDocument();
    expect(screen.queryByRole('textbox', { name: 'CIDR 2' })).not.toBeInTheDocument();
  });

  it('submits the expected shared IPv4 payload and opens the new pool details', async () => {
    let capturedRequest: ExternalIPPoolsCreateRequest | undefined;
    const { user } = renderCreatePage({
      onExternalIPPoolCreate: (req) => {
        capturedRequest = req;
        return create(ExternalIPPoolsCreateResponseSchema, {
          object: { id: 'new-external-ip-pool-1' },
        });
      },
    });

    await fillForm(user, 'prod-v4', '192.168.1.0/24');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith(DETAILS_PATH);
    });
    expect(capturedRequest?.object?.metadata?.name).toBe('prod-v4');
    expect(capturedRequest?.object?.metadata?.tenant).toBe('shared');
    expect(capturedRequest?.object?.spec?.ipFamily).toBe(IPFamily.IP_FAMILY_IPV4);
    expect(capturedRequest?.object?.spec?.cidrs).toEqual(['192.168.1.0/24']);
  }, 15000);

  it('trims CIDR values in the create payload', async () => {
    let capturedRequest: ExternalIPPoolsCreateRequest | undefined;
    const { user } = renderCreatePage({
      onExternalIPPoolCreate: (req) => {
        capturedRequest = req;
        return create(ExternalIPPoolsCreateResponseSchema, {
          object: { id: 'new-external-ip-pool-1' },
        });
      },
    });

    await fillForm(user, 'prod-v4', '  192.168.1.0/24  ');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith(DETAILS_PATH);
    });
    expect(capturedRequest?.object?.spec?.cidrs).toEqual(['192.168.1.0/24']);
  }, 15000);

  it('shows a field error for an invalid name and keeps the entered values', async () => {
    const onExternalIPPoolCreate = vi.fn();
    const { user } = renderCreatePage({ onExternalIPPoolCreate });

    await fillForm(user, 'Invalid_Name', '192.168.1.0/24');

    expect(
      await screen.findByText(
        'Name must only contain lowercase letters (a-z), digits (0-9), and hyphens (-)',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('Invalid_Name');
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(onExternalIPPoolCreate).not.toHaveBeenCalled();
  });

  it('shows a field error for a malformed CIDR', async () => {
    const onExternalIPPoolCreate = vi.fn();
    const { user } = renderCreatePage({ onExternalIPPoolCreate });

    await fillForm(user, 'prod-v4', 'not-a-cidr');
    await user.tab();

    expect(await screen.findByText('Invalid IPv4 CIDR notation')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(onExternalIPPoolCreate).not.toHaveBeenCalled();
  });

  it('shows a CIDR field error for a host address and submits after correction', async () => {
    let capturedRequest: ExternalIPPoolsCreateRequest | undefined;
    const { user } = renderCreatePage({
      onExternalIPPoolCreate: (req) => {
        capturedRequest = req;
        return create(ExternalIPPoolsCreateResponseSchema, {
          object: { id: 'new-external-ip-pool-1' },
        });
      },
    });

    const cidrInput = await screen.findByRole('textbox', { name: 'IPv4 CIDR' });
    await fillForm(user, 'prod-v4', '2.3.4.5/23');
    await user.tab();

    await screen.findByText('Use 2.3.4.0/23 instead. CIDRs must start at the network address.');
    expect(cidrInput).toHaveAttribute('aria-invalid', 'true');
    expect(cidrInput).toHaveAccessibleDescription(/Use 2\.3\.4\.0\/23 instead/);
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();

    await user.clear(cidrInput);
    await user.type(cidrInput, '2.3.4.0/23');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith(DETAILS_PATH);
    });
    expect(capturedRequest?.object?.spec?.cidrs).toEqual(['2.3.4.0/23']);
  }, 15000);

  it('rejects an IPv6 CIDR', async () => {
    const onExternalIPPoolCreate = vi.fn();
    const { user } = renderCreatePage({ onExternalIPPoolCreate });

    await fillForm(user, 'prod-v4', 'fd01::/48');
    await user.tab();

    expect(await screen.findByText('Invalid IPv4 CIDR notation')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(onExternalIPPoolCreate).not.toHaveBeenCalled();
  });

  it('shows a form-level error and does not navigate when the name already exists', async () => {
    const { user } = renderCreatePage({
      onExternalIPPoolCreate: () => {
        throw new ConnectError('External IP pool name already exists', Code.AlreadyExists);
      },
    });

    await fillForm(user, 'prod-v4', '192.168.1.0/24');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Failed to create external IP pool')).toBeInTheDocument();
    });
    expect(screen.getByText('External IP pool name already exists')).toBeInTheDocument();
    expect(mockNavigate).not.toHaveBeenCalled();
    // Entered values are kept.
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('prod-v4');
    expect(screen.getByRole('textbox', { name: 'IPv4 CIDR' })).toHaveValue('192.168.1.0/24');
  }, 15000);

  it('navigates back to the list on cancel', async () => {
    const { user } = renderCreatePage();

    await user.click(await screen.findByRole('button', { name: 'Cancel' }));

    expect(mockNavigate).toHaveBeenCalledWith(LIST_PATH);
  });

  describe('readiness gate', () => {
    it('blocks the form when the network class is not Ready', async () => {
      const onExternalIPPoolCreate = vi.fn();
      const { user } = renderWithProviders(<ExternalIpPoolCreatePage />, {
        apiFixtures: {
          networkClasses: [makeNetworkClass({ status: { state: NetworkClassState.PENDING } })],
        },
        transportOverrides: { onExternalIPPoolCreate },
      });

      expect(
        await screen.findByText('Available when the network class is Ready.'),
      ).toBeInTheDocument();
      expect(screen.queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Create' })).not.toBeInTheDocument();
      expect(onExternalIPPoolCreate).not.toHaveBeenCalled();

      await user.click(screen.getByRole('button', { name: 'Cancel' }));
      expect(mockNavigate).toHaveBeenCalledWith(LIST_PATH);
    });

    it('blocks the form when the network class is missing', async () => {
      renderWithProviders(<ExternalIpPoolCreatePage />);

      expect(
        await screen.findByText('Available when the network class is Ready.'),
      ).toBeInTheDocument();
      expect(screen.queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument();
    });
  });
});
