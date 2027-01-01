import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { ClustersListRequest } from '@osac/types';
import {
  AddOnOperatorSchema as PrivateAddOnOperatorSchema,
  type AddOnOperatorsListRequest as PrivateAddOnOperatorsListRequest,
  type AddOnOperatorsUpdateRequest as PrivateAddOnOperatorsUpdateRequest,
} from '@osac/types/private';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import AddOnOperatorsPage from './AddOnOperatorsPage';

const makeOperator = (id: string, published = false) =>
  create(PrivateAddOnOperatorSchema, {
    id,
    title: 'Operator ' + id,
    description: 'Description for ' + id,
    minOcpVersion: '4.17',
    published,
  });

beforeEach(() => localStorage.clear());

describe('AddOnOperatorsPage', () => {
  it('shows both publication states and detail links in card and table views', async () => {
    const operators = [makeOperator('alpha'), makeOperator('beta', true)];
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: operators },
    });

    expect(await screen.findByRole('link', { name: 'Operator alpha' })).toHaveAttribute(
      'href',
      '/admin/infrastructure/add-on-operators/alpha',
    );
    const alphaSwitch = screen.getByRole('switch', { name: 'Publish Operator alpha' });
    const betaSwitch = screen.getByRole('switch', { name: 'Publish Operator beta' });
    expect(alphaSwitch).not.toBeChecked();
    expect(betaSwitch).toBeChecked();
    expect(alphaSwitch.closest('label')).not.toHaveTextContent('Unpublished');
    expect(betaSwitch.closest('label')).not.toHaveTextContent('Live');

    await user.click(screen.getByRole('button', { name: 'List view' }));
    const alphaRow = screen.getByRole('row', { name: /Operator alpha/ });
    const betaRow = screen.getByRole('row', { name: /Operator beta/ });
    expect(within(alphaRow).getByText('Unpublished')).toBeInTheDocument();
    expect(within(betaRow).getByText('Live')).toBeInTheDocument();
    expect(within(alphaRow).getByRole('link', { name: 'Operator alpha' })).toHaveAttribute(
      'href',
      '/admin/infrastructure/add-on-operators/alpha',
    );
    expect(
      within(alphaRow).getByRole('button', { name: 'Actions for Operator alpha' }),
    ).toBeInTheDocument();
    expect(
      within(betaRow).getByRole('button', { name: 'Actions for Operator beta' }),
    ).toBeInTheDocument();
    expect(within(alphaRow).queryByRole('switch')).not.toBeInTheDocument();
  });

  it('publishes only the generated masked field, shows progress, and refreshes private queries', async () => {
    const operator = makeOperator('alpha');
    let release: () => void = () => undefined;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const requests: PrivateAddOnOperatorsUpdateRequest[] = [];
    const listRequests = vi.fn();
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: [operator] },
      transportOverrides: {
        onPrivateAddOnOperatorList: () => {
          listRequests();
          return { items: [operator], size: 1, total: 1 };
        },
        onPrivateAddOnOperatorUpdate: async (request) => {
          requests.push(request);
          await pending;
          operator.published = request.object?.published;
          return { object: operator };
        },
      },
    });

    const publication = await screen.findByRole('switch', { name: 'Publish Operator alpha' });
    await user.click(publication);
    expect(publication).not.toBeChecked();
    expect(publication).toBeDisabled();
    expect(screen.getByRole('status')).toHaveTextContent('Publishing...');
    expect(requests).toHaveLength(1);
    expect(requests[0].object?.id).toBe('alpha');
    expect(requests[0].object?.published).toBe(true);
    expect(requests[0].updateMask?.paths).toEqual(['published']);
    expect(requests[0].lock).toBe(false);

    act(() => release());
    await waitFor(() => expect(publication).toBeChecked());
    await waitFor(() => expect(listRequests).toHaveBeenCalledTimes(2));
  });

  it('unpublishes through the table action menu', async () => {
    localStorage.setItem(getViewTypePrefKey('add-on-operators'), 'list');
    const operator = makeOperator('alpha', true);
    let release: () => void = () => undefined;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: [operator] },
      transportOverrides: {
        onPrivateAddOnOperatorUpdate: async (request) => {
          await pending;
          operator.published = request.object?.published;
          return { object: operator };
        },
      },
    });

    const row = await screen.findByRole('row', { name: /Operator alpha/ });
    const actions = within(row).getByRole('button', { name: 'Actions for Operator alpha' });
    await user.click(actions);
    await user.click(screen.getByRole('menuitem', { name: 'Unpublish Operator alpha' }));
    expect(actions).toBeDisabled();
    expect(within(row).getByRole('status')).toHaveTextContent('Unpublishing...');
    act(() => release());
    await waitFor(() => expect(within(row).getByText('Unpublished')).toBeInTheDocument());
    expect(within(row).queryByRole('status')).not.toBeInTheDocument();
    await user.click(actions);
    expect(screen.getByRole('menuitem', { name: 'Publish Operator alpha' })).toBeInTheDocument();
    expect(operator.published).toBe(false);
  });

  it('keeps the live table status when unpublishing fails', async () => {
    localStorage.setItem(getViewTypePrefKey('add-on-operators'), 'list');
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: [makeOperator('alpha', true)] },
      transportOverrides: {
        onPrivateAddOnOperatorUpdate: () => {
          throw new ConnectError('publication denied by server', Code.PermissionDenied);
        },
      },
    });

    const row = await screen.findByRole('row', { name: /Operator alpha/ });
    await user.click(within(row).getByRole('button', { name: 'Actions for Operator alpha' }));
    await user.click(screen.getByRole('menuitem', { name: 'Unpublish Operator alpha' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('publication denied by server');
    expect(within(row).getByText('Live')).toBeInTheDocument();
  });

  it('operates the card publication switch from the keyboard', async () => {
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: [makeOperator('alpha')] },
    });

    const publication = await screen.findByRole('switch', { name: 'Publish Operator alpha' });
    publication.focus();
    await user.keyboard(' ');
    await waitFor(() => expect(publication).toBeChecked());
  });

  it('keeps the previous state and announces the server error on failure', async () => {
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: [makeOperator('alpha')] },
      transportOverrides: {
        onPrivateAddOnOperatorUpdate: () => {
          throw new ConnectError('publication denied by server', Code.PermissionDenied);
        },
      },
    });

    const publication = await screen.findByRole('switch', { name: 'Publish Operator alpha' });
    await user.click(publication);
    expect(await screen.findByText(/publication denied by server/)).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('publication denied by server');
    expect(publication).not.toBeChecked();
    expect(screen.getAllByText('Unpublished').length).toBeGreaterThan(0);
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  it('uses server paging and resets the offset when searching', async () => {
    const operators = Array.from({ length: 12 }, (_unused, index) =>
      makeOperator(String(index + 1).padStart(2, '0')),
    );
    const requests: PrivateAddOnOperatorsListRequest[] = [];
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      apiFixtures: { privateAddOnOperators: operators },
      transportOverrides: {
        onPrivateAddOnOperatorList: (request) => {
          requests.push(request);
          const search = request.filter?.includes('12') ? '12' : '';
          const matching = operators.filter((operator) => operator.title.includes(search));
          const items = matching.slice(
            request.offset ?? 0,
            (request.offset ?? 0) + (request.limit ?? 10),
          );
          return { items, size: items.length, total: matching.length };
        },
      },
    });

    expect(await screen.findByRole('link', { name: 'Operator 01' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Operator 12' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /next page/i }));
    expect(await screen.findByRole('link', { name: 'Operator 12' })).toBeInTheDocument();
    expect(requests.at(-1)?.offset).toBe(10);
    expect(requests.at(-1)?.limit).toBe(10);

    await user.type(screen.getByRole('textbox', { name: 'Search add-on operators' }), '12');
    await waitFor(() => {
      expect(requests.at(-1)?.filter).toBe('this.title.contains("12")');
      expect(requests.at(-1)?.offset).toBe(0);
    });
    expect(await screen.findByRole('link', { name: 'Operator 12' })).toBeInTheDocument();
  });

  it('returns to the last valid page when a completed response is out of range', async () => {
    const operators = Array.from({ length: 12 }, (_unused, index) =>
      makeOperator(String(index + 1).padStart(2, '0')),
    );
    const requests: PrivateAddOnOperatorsListRequest[] = [];
    renderWithProviders(<AddOnOperatorsPage />, {
      routerEntries: ['/admin/infrastructure/add-on-operators?page=5'],
      transportOverrides: {
        onPrivateAddOnOperatorList: (request) => {
          requests.push(request);
          const items = operators.slice(request.offset ?? 0, (request.offset ?? 0) + 10);
          return { items, size: items.length, total: operators.length };
        },
      },
    });

    expect(await screen.findByRole('link', { name: 'Operator 11' })).toBeInTheDocument();
    expect(requests.map((request) => request.offset)).toEqual([40, 10]);
    expect(screen.queryByRole('heading', { name: 'No add-on operators found' })).toBeNull();
  });

  it('keeps the empty state without refetching when the total is zero', async () => {
    const requests: PrivateAddOnOperatorsListRequest[] = [];
    renderWithProviders(<AddOnOperatorsPage />, {
      routerEntries: ['/admin/infrastructure/add-on-operators?page=5'],
      transportOverrides: {
        onPrivateAddOnOperatorList: (request) => {
          requests.push(request);
          return { items: [], size: 0, total: 0 };
        },
      },
    });

    expect(
      await screen.findByRole('heading', { name: 'No add-on operators found' }),
    ).toBeInTheDocument();
    expect(requests.map((request) => request.offset)).toEqual([40]);
  });

  it('shows an empty state and retries a failed list request', async () => {
    const attempts = vi.fn();
    const { user } = renderWithProviders(<AddOnOperatorsPage />, {
      transportOverrides: {
        onPrivateAddOnOperatorList: () => {
          if (attempts.mock.calls.length === 0) {
            attempts();
            throw new ConnectError('inventory unavailable', Code.Unavailable);
          }
          attempts();
          return { items: [], size: 0, total: 0 };
        },
      },
    });

    expect(await screen.findByText(/inventory unavailable/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(
      await screen.findByRole('heading', { name: 'No add-on operators found' }),
    ).toBeInTheDocument();
    expect(attempts).toHaveBeenCalledTimes(2);
  });

  it('shows loading while the inventory request is pending', async () => {
    let release: () => void = () => undefined;
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    renderWithProviders(<AddOnOperatorsPage />, {
      transportOverrides: {
        onPrivateAddOnOperatorList: async () => {
          await pending;
          return { items: [], size: 0, total: 0 };
        },
      },
    });

    expect(screen.getByRole('progressbar')).toBeInTheDocument();
    act(() => release());
    expect(
      await screen.findByRole('heading', { name: 'No add-on operators found' }),
    ).toBeInTheDocument();
  });

  it('does not expose publication controls to a non-provider role', async () => {
    renderWithProviders(<AddOnOperatorsPage />, {
      session: { role: 'tenant-admin' },
      apiFixtures: { privateAddOnOperators: [makeOperator('alpha')] },
    });

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByRole('switch')).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Operator alpha' })).not.toBeInTheDocument();
  });
});

it('loads the server-counted status breakdown when the operator card is expanded', async () => {
  const operator = create(PrivateAddOnOperatorSchema, {
    id: 'gpu-id',
    title: 'GPU Operator',
    metadata: { name: 'gpu-operator' },
  });
  const onClusterList = vi.fn(({ filter, limit }: ClustersListRequest) => {
    expect(limit).toBe(0);
    expect(filter).toContain('ref.id == "gpu-id"');
    return {
      items: [],
      total: filter?.includes('status.state == 4')
        ? 12
        : filter?.includes('status.state == 3')
          ? 32
          : filter?.includes('status.state')
            ? 0
            : 44,
    };
  });
  const { user } = renderWithProviders(<AddOnOperatorsPage />, {
    apiFixtures: { privateAddOnOperators: [operator] },
    transportOverrides: { onClusterList },
  });

  expect(await screen.findByRole('link', { name: 'GPU Operator' })).toBeInTheDocument();
  expect(await screen.findByText(/44 clusters/)).toBeInTheDocument();
  expect(onClusterList).toHaveBeenCalledTimes(1);
  expect(screen.queryByText('12 Failed')).not.toBeInTheDocument();

  const breakdown = screen.getByRole('button', {
    name: 'Installation status counts for GPU Operator',
  });
  breakdown.focus();
  await user.keyboard('{Enter}');

  expect(await screen.findByText('12 Failed')).toBeInTheDocument();
  expect(screen.getByText('32 Installed')).toBeInTheDocument();
  expect(onClusterList).toHaveBeenCalledTimes(5);
  expect(screen.getAllByRole('switch', { name: 'Publish GPU Operator' })).toHaveLength(1);
});
