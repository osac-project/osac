import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type ExternalIPPool,
  ExternalIPPoolSchema,
  type ExternalIPsCreateRequest,
  ExternalIPsCreateResponseSchema,
  IPFamily,
  type Project,
  ProjectState,
} from '@osac/types';

import ExternalIpCreatePage from './ExternalIpCreatePage';
import type { MockTransportOverrides } from '../../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const LIST_PATH = '/networking/external-ips';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
    useBlocker: () => ({ state: 'unblocked' as const }),
  };
});

const makeProject = (id: string, name: string): Project =>
  ({
    id,
    metadata: { name },
    spec: { title: name },
    status: { state: ProjectState.ACTIVE },
  }) as Project;

const makePool = (id: string, name: string, available = 8n): ExternalIPPool =>
  create(ExternalIPPoolSchema, {
    id,
    metadata: { name },
    spec: { ipFamily: IPFamily.IP_FAMILY_IPV4 },
    status: { available },
  });

const renderCreatePage = (
  overrides?: MockTransportOverrides,
  pools: ExternalIPPool[] = [makePool('pool-1', 'public-edge')],
) =>
  renderWithProviders(<ExternalIpCreatePage />, {
    transportOverrides: overrides,
    apiFixtures: {
      projects: [makeProject('p-1', '')],
      externalIpPools: pools,
    },
  });

const fillValidForm = async (user: UserEvent) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), 'edge-ip');
  const projectToggle = await waitFor(() => {
    const toggle = screen.getByRole('button', {
      name: (_accessibleName, element) => element.id === 'metadata.project',
    });
    expect(toggle).not.toBeDisabled();
    return toggle;
  });
  await user.click(projectToggle);
  await user.click(screen.getByRole('option', { name: 'Root' }));
  expect(projectToggle).toHaveTextContent('Root');
  expect(screen.queryByText('Project is required')).not.toBeInTheDocument();
  await waitFor(() => {
    expect(screen.getByPlaceholderText('Select an external IP pool')).toBeEnabled();
  });
};

describe('ExternalIpCreatePage', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('renders the breadcrumb and form fields on one page', async () => {
    renderCreatePage();

    expect(screen.getByRole('heading', { name: 'Create external IP' })).toBeInTheDocument();
    expect(screen.getByText('External IPs')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create external IP' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeInTheDocument();
    // The single pool is auto-selected; its name shows in the typeahead input.
    const poolInput = await screen.findByPlaceholderText('Select an external IP pool');
    await waitFor(() => {
      expect(poolInput).toBeEnabled();
      expect(poolInput).toHaveValue('public-edge');
    });
  });

  it('creates an external IP with the entered values and navigates to the list', async () => {
    const onExternalIpCreate = vi.fn((req: ExternalIPsCreateRequest) =>
      create(ExternalIPsCreateResponseSchema, {
        object: {
          id: 'eip-1',
          metadata: req.object?.metadata,
          spec: req.object?.spec,
        },
      }),
    );
    const { user } = renderCreatePage({ onExternalIpCreate });

    await fillValidForm(user);
    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    // No details page exists, so the create is confirmed with a toast.
    expect(await screen.findByText('External IP edge-ip created')).toBeInTheDocument();
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith(LIST_PATH);
    });
    expect(onExternalIpCreate).toHaveBeenCalledTimes(1);
    expect(onExternalIpCreate.mock.calls[0][0].object).toMatchObject({
      metadata: { name: 'edge-ip', project: '' },
      spec: { pool: { id: 'pool-1', name: 'public-edge' } },
    });
  });

  it('shows pool capacity and disables a zero-capacity pool', async () => {
    const { user } = renderCreatePage(undefined, [
      makePool('pool-1', 'public-edge'),
      makePool('pool-2', 'exhausted-edge', 0n),
    ]);

    const poolToggle = await waitFor(() => {
      const toggle = screen.getByLabelText(/^IP pool/);
      expect(toggle).not.toBeDisabled();
      return toggle;
    });
    await user.click(poolToggle);

    const exhausted = screen.getByRole('option', { name: /exhausted-edge/ });
    expect(exhausted).toHaveAttribute('aria-disabled', 'true');
    const available = screen.getByRole('option', { name: /public-edge/ });
    expect(available).not.toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByText('8 available')).toBeInTheDocument();
  });

  it('shows an error and keeps the values when create fails', async () => {
    const { user } = renderCreatePage({
      onExternalIpCreate: () => {
        throw new ConnectError('pool exhausted', Code.ResourceExhausted);
      },
    });

    await fillValidForm(user);
    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    expect(await screen.findByText('Failed to create external IP')).toBeInTheDocument();
    expect(screen.getByText('pool exhausted')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('edge-ip');
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('cancels back to the list without creating', async () => {
    const onExternalIpCreate = vi.fn();
    const { user } = renderCreatePage({ onExternalIpCreate });

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(onExternalIpCreate).not.toHaveBeenCalled();
    expect(mockNavigate).toHaveBeenCalledWith(LIST_PATH);
  });

  it('shows validation errors on an empty submit', async () => {
    const onExternalIpCreate = vi.fn();
    // Two pools, so the pool field has nothing to auto-select.
    const { user } = renderCreatePage({ onExternalIpCreate }, [
      makePool('pool-1', 'public-edge'),
      makePool('pool-2', 'edge-v4'),
    ]);

    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    expect(await screen.findByText('Name is required')).toBeInTheDocument();
    expect(screen.getByText('An external IP pool is required')).toBeInTheDocument();
    expect(onExternalIpCreate).not.toHaveBeenCalled();
    expect(mockNavigate).not.toHaveBeenCalled();
  });
});
