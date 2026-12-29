import { useState } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { ExternalIP, ExternalIPPool, Project } from '@osac/types';
import {
  ExternalIPPoolSchema,
  type ExternalIPsCreateRequest,
  ExternalIPsCreateResponseSchema,
  IPFamily,
  ProjectState,
} from '@osac/types';

import ExternalIpCreateModal from './ExternalIpCreateModal';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const makePool = (id: string, name: string, available = 8n): ExternalIPPool =>
  create(ExternalIPPoolSchema, {
    id,
    metadata: { name },
    spec: { ipFamily: IPFamily.IP_FAMILY_IPV4 },
    status: { available },
  });

const Harness = ({
  onCreated,
  project = 'team-a',
}: {
  onCreated: (externalIp: ExternalIP) => void;
  project?: string;
}) => {
  const [open, setOpen] = useState(true);

  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        reopen-modal
      </button>
      {open ? (
        <ExternalIpCreateModal
          project={project}
          onCreated={(externalIp) => {
            onCreated(externalIp);
            setOpen(false);
          }}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </>
  );
};

const renderModal = (transportOverrides?: MockTransportOverrides, project?: string) =>
  renderWithProviders(<Harness onCreated={vi.fn()} project={project} />, {
    transportOverrides,
    apiFixtures: {
      projects: [
        {
          id: 'p-1',
          metadata: { name: 'team-a' },
          spec: { title: 'team-a' },
          status: { state: ProjectState.ACTIVE },
        } as Project,
      ],
      externalIpPools: [makePool('pool-1', 'public-edge')],
    },
  });

describe('ExternalIpCreateModal', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('shows the network project as plain text', async () => {
    renderModal();

    expect(await screen.findByText('team-a')).toBeInTheDocument();
    // No input control for the project, and no required asterisk on it.
    expect(screen.queryByLabelText('Project')).not.toBeInTheDocument();
    const label = screen.getByText('Project');
    expect(
      label.closest('.pf-v6-c-form__group')?.querySelector('.pf-v6-c-form__label-required'),
    ).toBeNull();
  });

  it('shows the tenant root project as Root', async () => {
    renderWithProviders(
      <ExternalIpCreateModal project="" onCreated={vi.fn()} onClose={vi.fn()} />,
      { apiFixtures: { externalIpPools: [] } },
    );

    expect(await screen.findByText('Root')).toBeInTheDocument();
  });

  it('creates the external IP in the network project', async () => {
    const onExternalIpCreate = vi.fn((req: ExternalIPsCreateRequest) =>
      create(ExternalIPsCreateResponseSchema, {
        object: {
          id: 'eip-new',
          metadata: req.object?.metadata,
          spec: req.object?.spec,
        },
      }),
    );
    const { user } = renderModal({ onExternalIpCreate });

    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'inline-ip');
    // The single pool is auto-selected.
    await waitFor(() => {
      expect(screen.getByPlaceholderText('Select an external IP pool')).toHaveValue('public-edge');
    });
    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    await waitFor(() => {
      expect(onExternalIpCreate).toHaveBeenCalledTimes(1);
    });
    expect(onExternalIpCreate.mock.calls[0][0].object).toMatchObject({
      metadata: { name: 'inline-ip', project: 'team-a' },
      spec: { pool: { id: 'pool-1', name: 'public-edge' } },
    });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('keeps the entered values when create fails', async () => {
    const { user } = renderModal({
      onExternalIpCreate: () => {
        throw new ConnectError('pool exhausted', Code.ResourceExhausted);
      },
    });

    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'inline-ip');
    await waitFor(() => {
      expect(screen.getByPlaceholderText('Select an external IP pool')).toHaveValue('public-edge');
    });
    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    expect(await screen.findByText('Failed to create external IP')).toBeInTheDocument();
    expect(screen.getByText('pool exhausted')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('inline-ip');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  it('starts fresh when cancelled and reopened', async () => {
    const { user } = renderModal();

    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'discarded-ip');
    await waitFor(() => {
      expect(screen.getByPlaceholderText('Select an external IP pool')).toHaveValue('public-edge');
    });
    await user.click(screen.getAllByRole('button', { name: 'Cancel' })[0]);

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'reopen-modal' }));
    expect(await screen.findByRole('textbox', { name: 'Name' })).toHaveValue('');
  });

  it('blocks an empty submit with field errors and disables zero-capacity pools', async () => {
    const onExternalIpCreate = vi.fn();
    const { user } = renderWithProviders(<Harness onCreated={vi.fn()} project="team-a" />, {
      transportOverrides: { onExternalIpCreate },
      apiFixtures: {
        projects: [
          {
            id: 'p-1',
            metadata: { name: 'team-a' },
            spec: { title: 'team-a' },
            status: { state: ProjectState.ACTIVE },
          } as Project,
        ],
        externalIpPools: [makePool('pool-1', 'public-edge'), makePool('pool-2', 'full-edge', 0n)],
      },
    });

    await user.click(screen.getByRole('button', { name: 'Create external IP' }));

    expect(await screen.findByText('Name is required')).toBeInTheDocument();
    expect(screen.getByText('An external IP pool is required')).toBeInTheDocument();
    expect(onExternalIpCreate).not.toHaveBeenCalled();

    const poolToggle = screen.getByLabelText(/^IP pool/);
    await user.click(poolToggle);
    expect(screen.getByRole('option', { name: /full-edge/ })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });
});
