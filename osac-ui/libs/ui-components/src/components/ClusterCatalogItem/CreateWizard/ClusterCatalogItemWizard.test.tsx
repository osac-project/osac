import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type AddOnOperator,
  AddOnOperatorSchema,
  type AddOnOperatorsListRequest,
  type BareMetalInstanceType,
  type ClusterCatalogItem,
  ClusterCatalogItemSchema,
  type ClusterTemplate,
  type ClusterVersion,
  ClusterVersionState,
} from '@osac/types';

import ClusterCatalogItemWizard from './ClusterCatalogItemWizard';
import type { UserRole } from '../../../shellTypes';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return { ...actual, useNavigate: () => mockNavigate };
});

vi.mock('@osac/ui-components/hooks/use-session.tsx', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@osac/ui-components/hooks/use-session.tsx')>();
  return {
    ...actual,
    useSession: vi.fn(() => ({
      role: 'tenant-admin',
      username: 'test-user',
      tenantId: 'test-tenant',
    })),
  };
});

const { useSession } = await import('@osac/ui-components/hooks/use-session.tsx');

const makeSession = (role: UserRole) => ({
  role,
  username: 'test-user',
  tenantId: 'test-tenant',
  enabledServices: [],
  userTheme: 'system' as const,
  userContrast: 'system' as const,
  resolvedTheme: 'light' as const,
  resolvedContrast: 'glass' as const,
  setUserTheme: vi.fn(),
  setUserContrast: vi.fn(),
  projects: [],
  setProjects: vi.fn(),
});

const TEMPLATE = { id: 'template-1', metadata: { name: 'Cluster template' } } as ClusterTemplate;
const VERSION = {
  id: 'version-1',
  metadata: { name: '4-17-0' },
  spec: { version: '4.17.0', state: ClusterVersionState.ACTIVE, enabled: true },
} as ClusterVersion;
const HOST_TYPE = { id: 'bmit-1', metadata: { name: 'worker' } } as BareMetalInstanceType;
const CORE = create(AddOnOperatorSchema, {
  id: 'core',
  title: 'Core',
  metadata: { name: 'core', tenant: 'shared', project: 'platform' },
});
const METRICS = create(AddOnOperatorSchema, {
  id: 'metrics',
  title: 'Metrics',
  metadata: { name: 'metrics', tenant: 'shared', project: 'platform' },
  dependencies: [{ id: 'core', name: 'core' }],
});

const apiFixtures = {
  clusterTemplates: [TEMPLATE],
  clusterVersions: [VERSION],
  publicBaremetalInstanceTypes: [HOST_TYPE],
};

const renderWizard = (
  item?: ClusterCatalogItem,
  transportOverrides: Record<string, unknown> = {},
  addOnOperators: AddOnOperator[] = [],
) =>
  renderWithProviders(<ClusterCatalogItemWizard item={item} />, {
    apiFixtures: { ...apiFixtures, addOnOperators },
    transportOverrides: transportOverrides as never,
  });

const fillGeneralStep = async (user: ReturnType<typeof renderWizard>['user'], name: string) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), name);
  await user.click(screen.getByPlaceholderText('Select a provisioning template'));
  await user.click(await screen.findByText('Cluster template'));
};

const goToReview = async (user: ReturnType<typeof renderWizard>['user']) => {
  await fillGeneralStep(user, 'my-cluster-item');
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

describe('ClusterCatalogItemWizard', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
    vi.mocked(useSession).mockReturnValue(makeSession('tenant-admin'));
  });

  it('shows General, Configuration, Add-on operators, Networking, and Review steps', () => {
    renderWizard();

    const nav = screen.getByRole('navigation', { name: 'Create cluster catalog item steps' });
    expect(within(nav).getByText('General')).toBeInTheDocument();
    expect(within(nav).getByText('Configuration')).toBeInTheDocument();
    expect(within(nav).getByText('Add-on operators')).toBeInTheDocument();
    expect(within(nav).getByText('Networking')).toBeInTheDocument();
    expect(within(nav).getByText('Review')).toBeInTheDocument();
    expect(within(nav).queryByText('Storage')).not.toBeInTheDocument();
  });

  it('shows service-specific descriptions and omits infrastructure controls', async () => {
    const { user } = renderWizard();

    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(
      await screen.findByText(
        'Configure the cluster version and node sets for clusters created from this catalog item. Users can change editable fields, which may have a default value. Lock fields to enforce their configured values.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Version')).toBeInTheDocument();
    expect(screen.queryByText(/run strategy/i)).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('heading', { name: 'Add-on operators' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(
      await screen.findByText(
        'Configure the pod CIDR and service CIDR for clusters created from this catalog item. Users can change editable fields, which may have a default value. Lock fields to enforce their configured values.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Pod CIDR')).toBeInTheDocument();
    expect(screen.getByLabelText('Service CIDR')).toBeInTheDocument();
    expect(screen.queryByText('Infrastructure Networking')).not.toBeInTheDocument();
    expect(screen.queryByText(/SSH public key/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/Pull secret/i)).not.toBeInTheDocument();
    expect(screen.queryByText(/external IP/i)).not.toBeInTheDocument();
  });

  it('allows removing the initial node set from catalog authoring', async () => {
    const existingItem = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: TEMPLATE.id },
      fields: {
        nodeSets: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
                items: {
                  workers: {
                    size: 2,
                    worker: {
                      case: 'bareMetal',
                      value: {
                        instanceType: { id: HOST_TYPE.id },
                      },
                    },
                  },
                },
              },
            },
          },
        },
      },
    });
    const { user } = renderWizard(existingItem);

    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Node set 1')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Remove node set' }));

    expect(screen.queryByText('Node set 1')).not.toBeInTheDocument();
    expect(screen.getByText('No node sets added yet.')).toBeInTheDocument();
  });

  it('ends review with the tenant-admin unpublished alert', async () => {
    const { user } = renderWizard();

    await goToReview(user);

    expect(await screen.findByRole('heading', { name: 'Review and create' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Details' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Compute configuration' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Networking' })).toBeInTheDocument();
    expect(screen.getAllByText('Not set')).toHaveLength(4);
    expect(screen.getByText('Unpublished')).toBeInTheDocument();
    expect(
      screen.getByText(
        'Confirm your settings before creating the catalog item. It will be saved as unpublished until you publish it.',
      ),
    ).toBeInTheDocument();
  });

  it('uses the simple host type and size display for a catalog node set', async () => {
    const { user } = renderWizard();

    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click((await screen.findAllByRole('switch'))[1]);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'workers');
    await user.click(screen.getByRole('button', { name: 'Host type' }));
    await user.click(await screen.findByRole('option', { name: 'worker' }));
    await user.type(screen.getByRole('spinbutton', { name: 'Nodes' }), '1');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('worker: 1')).toBeInTheDocument();
  });

  it('adds a required node set and prevents removing the last locked node set', async () => {
    const { user } = renderWizard();

    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    const switches = await screen.findAllByRole('switch');
    await user.click(switches[1]);

    expect(await screen.findByText('Node set 1')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove node set' })).toBeDisabled();
  });

  it('sends the shared host type reference by ID', async () => {
    const onCreate = vi.fn((req: { object?: unknown }) => ({
      object: { ...(req.object as object), id: 'catalog-item-1' },
    }));
    const { user } = renderWizard(undefined, { onClusterCatalogItemCreate: onCreate });

    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    const switches = await screen.findAllByRole('switch');
    await user.click(switches[1]);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'workers');
    await user.click(screen.getByRole('button', { name: 'Host type' }));
    await user.click(await screen.findByRole('option', { name: 'worker' }));
    await user.type(screen.getByRole('spinbutton', { name: 'Nodes' }), '3');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(onCreate).toHaveBeenCalledTimes(1));
    const request = onCreate.mock.calls[0][0] as {
      object?: { fields?: { nodeSets?: unknown } };
    };
    expect(request.object?.fields?.nodeSets).toMatchObject({
      behavior: {
        case: 'locked',
        value: {
          items: {
            workers: {
              size: 3,
              worker: {
                case: 'bareMetal',
                value: {
                  instanceType: { id: HOST_TYPE.id, name: 'worker', tenant: 'shared' },
                },
              },
            },
          },
        },
      },
    });
  });

  it('creates an unpublished item and omits empty editable fields', async () => {
    const onCreate = vi.fn((req: { object?: unknown }) => ({
      object: { ...(req.object as object), id: 'catalog-item-1' },
    }));
    const { user } = renderWizard(undefined, { onClusterCatalogItemCreate: onCreate });

    await goToReview(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(onCreate).toHaveBeenCalledTimes(1));
    const request = onCreate.mock.calls[0][0] as {
      object?: { fields?: Record<string, unknown>; published?: boolean };
    };
    expect(request.object?.published).toBe(false);
    expect(Object.keys(request.object?.fields ?? {}).filter((key) => key !== '$typeName')).toEqual(
      [],
    );
    expect(mockNavigate).toHaveBeenCalledWith('/catalog/clusters/catalog-item-1');
  });

  it('creates a locked list with dependencies and shows it in review', async () => {
    const onCreate = vi.fn((req: { object?: unknown }) => ({
      object: { ...(req.object as object), id: 'catalog-item-1' },
    }));
    const { user } = renderWizard(undefined, { onClusterCatalogItemCreate: onCreate }, [
      CORE,
      METRICS,
    ]);

    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(await screen.findByRole('checkbox', { name: 'Metrics' }, { timeout: 5000 }));
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeDisabled();
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove Metrics' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove Core' })).not.toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('Core');
    await user.click(screen.getByRole('switch', { name: 'Editable' }));
    expect(screen.getByRole('switch', { name: 'Locked' })).not.toBeChecked();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(
      screen.getByText('metrics (shared/platform), core (shared/platform)'),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(onCreate).toHaveBeenCalledOnce());
    const request = onCreate.mock.calls[0][0] as {
      object?: { fields?: { addOnOperators?: unknown } };
    };
    expect(request.object?.fields?.addOnOperators).toMatchObject({
      behavior: {
        case: 'locked',
        value: {
          items: [
            { id: 'metrics', name: 'metrics', tenant: 'shared', project: 'platform' },
            { id: 'core', name: 'core', tenant: 'shared', project: 'platform' },
          ],
        },
      },
    });
  });

  it('allows removing a dependency chip after its dependent is removed', async () => {
    const { user } = renderWizard(undefined, {}, [CORE, METRICS]);
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.click(await screen.findByRole('checkbox', { name: 'Metrics' }));
    await user.click(screen.getByRole('button', { name: 'Remove Metrics' }));
    expect(screen.getByText('1 selected')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Remove Core' }));
    expect(screen.getByText('0 selected')).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Core' })).not.toBeChecked();
  });

  it('removes only the closed name-only reference chip', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        addOnOperators: {
          behavior: {
            case: 'locked',
            value: { items: [{ name: 'first' }, { name: 'second' }] },
          },
        },
      },
    });
    const { user } = renderWizard(item);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.click(await screen.findByRole('button', { name: 'Remove first' }));
    expect(screen.getByText('1 selected')).toBeInTheDocument();
    expect(screen.queryByText('first')).not.toBeInTheDocument();
    expect(screen.getByText('second')).toBeInTheDocument();
  });

  it('keeps a resolved name-only dependency chip until its dependent is removed', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        addOnOperators: {
          behavior: {
            case: 'locked',
            value: {
              items: [
                { id: 'metrics', name: 'metrics', tenant: 'shared', project: 'platform' },
                { name: 'core', tenant: 'shared', project: 'platform' },
              ],
            },
          },
        },
      },
    });
    const { user } = renderWizard(item, {}, [CORE, METRICS]);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await screen.findByRole('button', { name: 'Remove Metrics' });
    expect(screen.queryByRole('button', { name: 'Remove Core' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Remove Metrics' }));
    await user.click(await screen.findByRole('button', { name: 'Remove Core' }));
    expect(screen.getByText('0 selected')).toBeInTheDocument();
  });

  it('requests the current server page and resets to the first page on search', async () => {
    const operators = Array.from({ length: 1001 }, (_, index) =>
      create(AddOnOperatorSchema, {
        id: `operator-${index}`,
        title: `Operator ${index}`,
        metadata: { name: `operator-${index}` },
      }),
    );
    const onList = vi.fn((request: AddOnOperatorsListRequest) => {
      const offset = request.offset ?? 0;
      const matches = request.filter ? [operators[1000]] : operators;
      const items = matches.slice(offset, offset + (request.limit ?? matches.length));
      return { items, size: items.length, total: matches.length };
    });
    const { user } = renderWizard(undefined, { onAddOnOperatorList: onList }, operators);
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByRole('checkbox', { name: 'Operator 0' })).toBeInTheDocument();
    const pagination = screen.getByRole('navigation', { name: 'Add-on operator pagination' });
    expect(within(pagination).getByRole('spinbutton', { name: 'Current page' })).toHaveAttribute(
      'max',
      '101',
    );
    expect(onList.mock.calls.map(([request]) => request)).toEqual([
      expect.objectContaining({ limit: 10, offset: 0 }),
    ]);
    await user.click(screen.getByRole('button', { name: 'Next page' }));
    expect(await screen.findByRole('checkbox', { name: 'Operator 10' })).toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Operator 0' })).not.toBeInTheDocument();
    expect(onList).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 10, offset: 10 }));

    await user.type(
      screen.getByRole('textbox', { name: 'Search add-on operators' }),
      'Operator 1000',
    );
    const result = await screen.findByRole('checkbox', { name: 'Operator 1000' });
    expect(within(pagination).getByRole('button', { name: 'Next page' })).toBeDisabled();
    expect(onList).toHaveBeenLastCalledWith(
      expect.objectContaining({
        filter:
          '(this.title.contains("Operator 1000") || this.metadata.name.contains("Operator 1000"))',
        limit: 10,
        offset: 0,
      }),
    );
    result.focus();
    await user.keyboard('[Space]');
    expect(result).toBeChecked();
  });

  it('batches off-page dependencies and reuses their metadata when selection changes', async () => {
    const relay = create(AddOnOperatorSchema, {
      id: 'relay',
      title: 'Relay',
      metadata: { name: 'relay' },
      dependencies: [{ id: 'storage' }],
    });
    const metrics = create(AddOnOperatorSchema, {
      id: METRICS.id,
      title: METRICS.title,
      metadata: METRICS.metadata,
      dependencies: [...METRICS.dependencies, { id: 'relay' }],
    });
    const storage = create(AddOnOperatorSchema, {
      id: 'storage',
      title: 'Storage',
      metadata: { name: 'storage' },
    });
    const onList = vi.fn((request: AddOnOperatorsListRequest) => {
      const items = !request.filter
        ? [metrics]
        : request.filter.includes('"storage"')
          ? [storage]
          : [CORE, relay];
      return { items, size: items.length, total: request.filter ? items.length : 101 };
    });
    const { user } = renderWizard(undefined, { onAddOnOperatorList: onList });
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.click(await screen.findByRole('checkbox', { name: 'Metrics' }));
    expect(screen.getByText('4 selected')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove Core' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove Storage' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Remove Metrics' }));
    expect(screen.getByText('3 selected')).toBeInTheDocument();
    expect(onList.mock.calls.map(([request]) => request)).toEqual([
      expect.objectContaining({ limit: 10, offset: 0 }),
      expect.objectContaining({ filter: '(this.id in ["core", "relay"])' }),
      expect.objectContaining({ filter: '(this.id in ["storage"])' }),
    ]);
  });

  it('loads operators with protobuf timestamps', async () => {
    const stamped = create(AddOnOperatorSchema, {
      id: 'stamped',
      title: 'Timestamped',
      metadata: {
        name: 'stamped',
        creationTimestamp: { seconds: 1764547200n },
      },
    });
    const { user } = renderWizard(undefined, {}, [stamped]);
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const checkbox = await screen.findByRole('checkbox', { name: 'Timestamped' });
    await waitFor(() => expect(checkbox).toBeEnabled());
    await user.click(checkbox);
    expect(screen.getByText('1 selected')).toBeInTheDocument();
  });

  it('resolves name-only dependencies within an empty project scope', async () => {
    const core = create(AddOnOperatorSchema, {
      id: 'core-empty-project',
      title: 'Core',
      metadata: { name: 'core', tenant: 'shared', project: '' },
    });
    const dependent = create(AddOnOperatorSchema, {
      id: 'dependent',
      title: 'Dependent',
      metadata: { name: 'dependent', tenant: 'shared', project: '' },
      dependencies: [{ name: 'core' }],
    });
    const otherScope = create(AddOnOperatorSchema, {
      id: 'core-other-project',
      title: 'Other core',
      metadata: { name: 'core', tenant: 'shared', project: 'other' },
    });
    const { user } = renderWizard(undefined, {}, [otherScope, core, dependent]);
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const checkbox = await screen.findByRole('checkbox', { name: 'Dependent' });
    await waitFor(() => expect(checkbox).toBeEnabled());
    await user.click(checkbox);
    expect(screen.getByText('2 selected')).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Other core' })).not.toBeChecked();
    expect(screen.queryByRole('button', { name: 'Remove Core' })).not.toBeInTheDocument();
  });

  it('distinguishes loading from an empty eligible catalog', async () => {
    let release!: () => void;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const { user } = renderWizard(undefined, {
      onAddOnOperatorList: async () => {
        await gate;
        return { items: [], size: 0, total: 0 };
      },
    });
    await fillGeneralStep(user, 'my-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('Loading add-on operators…')).toBeInTheDocument();
    expect(screen.queryByText('No add-on operators available')).not.toBeInTheDocument();
    release();
    expect(await screen.findByText('No add-on operators available')).toBeInTheDocument();
    const pagination = screen.getByRole('navigation', { name: 'Add-on operator pagination' });
    expect(within(pagination).getByRole('button', { name: 'Next page' })).toBeDisabled();
  });

  it('explains incompatible and excluded choices beside disabled controls', async () => {
    const gpu = create(AddOnOperatorSchema, {
      id: 'gpu',
      title: 'GPU',
      minOcpVersion: '4.18',
    });
    const conflicting = create(AddOnOperatorSchema, {
      id: 'other',
      title: 'Other',
      exclusions: [{ id: 'core', name: 'core' }],
    });
    const related = create(AddOnOperatorSchema, {
      id: 'related',
      title: 'Related',
      dependencies: [{ id: 'core', name: 'core' }],
      exclusions: [{ id: 'gpu', name: 'gpu' }],
    });
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        version: { behavior: { case: 'locked', value: { id: 'version-1', name: '4-17-0' } } },
      },
    });
    const { user } = renderWizard(item, {}, [CORE, gpu, conflicting, related]);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const gpuCheckbox = await screen.findByRole('checkbox', { name: 'GPU' });
    expect(gpuCheckbox).toBeDisabled();
    const gpuWarning = screen
      .getByText('GPU is incompatible with OpenShift 4.17.0')
      .closest('.pf-v6-c-label');
    expect(gpuWarning).toHaveAttribute('id', gpuCheckbox.getAttribute('aria-describedby'));
    expect(screen.getByText('OpenShift 4.18 or later')).toHaveClass('pf-v6-u-text-color-subtle');
    expect(screen.getByText('OpenShift 4.18 or later').tagName).toBe('SMALL');
    const relatedCard = screen.getByRole('checkbox', { name: 'Related' }).closest('article');
    if (!relatedCard) {
      throw new Error('Related operator card is missing');
    }
    expect(within(relatedCard).getByRole('list', { name: 'Dependencies' })).toHaveTextContent(
      'core',
    );
    expect(within(relatedCard).getByRole('list', { name: 'Exclusions' })).toHaveTextContent('gpu');
    await user.click(screen.getByRole('checkbox', { name: 'Core' }));
    const other = screen.getByRole('checkbox', { name: 'Other' });
    expect(other).toBeDisabled();
    expect(screen.getByText('Other cannot be used with Core')).toHaveAttribute(
      'id',
      other.getAttribute('aria-describedby'),
    );
  });

  it('describes the warning for an already selected incompatible operator', async () => {
    const gpu = create(AddOnOperatorSchema, {
      id: 'gpu',
      title: 'GPU',
      minOcpVersion: '4.18',
    });
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        version: { behavior: { case: 'locked', value: { id: 'version-1' } } },
        addOnOperators: {
          behavior: { case: 'locked', value: { items: [{ id: 'gpu', name: 'gpu' }] } },
        },
      },
    });
    const { user } = renderWizard(item, {}, [gpu]);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const checkbox = await screen.findByRole('checkbox', { name: 'GPU' });
    expect(checkbox).toBeChecked();
    expect(checkbox).toBeEnabled();
    const warning = await screen.findByText('GPU is incompatible with OpenShift 4.17.0');
    expect(warning.closest('.pf-v6-c-label')).toHaveAttribute(
      'id',
      checkbox.getAttribute('aria-describedby'),
    );
  });

  it('does not use a cluster version resource name as a compatibility version', async () => {
    const gpu = create(AddOnOperatorSchema, {
      id: 'gpu',
      title: 'GPU',
      minOcpVersion: '4.18',
    });
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        version: {
          behavior: { case: 'locked', value: { id: 'missing-version', name: '4-17-0' } },
        },
      },
    });
    const { user } = renderWizard(item, {}, [gpu]);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    const checkbox = await screen.findByRole('checkbox', { name: 'GPU' });
    await waitFor(() => expect(checkbox).toBeEnabled());
    expect(screen.queryByText(/GPU is incompatible/)).not.toBeInTheDocument();
  });

  it('shows a version lookup error and retries compatibility checking', async () => {
    const gpu = create(AddOnOperatorSchema, {
      id: 'gpu',
      title: 'GPU',
      minOcpVersion: '4.18',
    });
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        version: { behavior: { case: 'locked', value: { id: 'version-1' } } },
      },
    });
    let attempts = 0;
    const { user } = renderWizard(
      item,
      {
        onClusterVersionGet: () => {
          attempts += 1;
          if (attempts === 1) {
            throw new ConnectError('version lookup unavailable', Code.Unavailable);
          }
          return { object: VERSION };
        },
      },
      [gpu],
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Could not load cluster version details')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(
      await screen.findByText('GPU is incompatible with OpenShift 4.17.0'),
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'GPU' })).toBeDisabled();
  });

  it('keeps stored references visible during a read error and retries', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        addOnOperators: {
          behavior: { case: 'locked', value: { items: [{ id: 'core', name: 'stored-core' }] } },
        },
      },
    });
    let attempts = 0;
    const { user } = renderWizard(
      item,
      {
        onAddOnOperatorList: () => {
          attempts += 1;
          if (attempts === 1) {
            throw new ConnectError('lookup unavailable', Code.Unavailable);
          }
          return { items: [CORE], size: 1, total: 1 };
        },
      },
      [CORE],
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Could not load add-on operators')).toBeInTheDocument();
    expect(screen.getByText('stored-core')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('checkbox', { name: 'Core' })).toBeChecked();
  });

  it('retains the editable operator draft after a failed edit', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        addOnOperators: {
          behavior: {
            case: 'locked',
            value: { items: [{ id: 'core', name: 'core', tenant: 'shared', project: 'platform' }] },
          },
        },
      },
    });
    const onUpdate = vi.fn(() => {
      throw new ConnectError('save denied', Code.PermissionDenied);
    });
    const { user } = renderWizard(item, { onClusterCatalogItemUpdate: onUpdate }, [CORE, METRICS]);

    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('checkbox', { name: 'Core' })).toBeChecked();
    expect(screen.getByRole('switch', { name: 'Locked' })).not.toBeChecked();
    await user.click(screen.getByRole('switch', { name: 'Locked' }));
    await user.click(screen.getByRole('checkbox', { name: 'Metrics' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Edit' }));
    expect(await screen.findByText('Failed to edit resource')).toBeInTheDocument();
    expect(screen.getByText(/save denied/)).toBeInTheDocument();
    expect(mockNavigate).not.toHaveBeenCalled();
    await user.click(screen.getByRole('button', { name: 'Back' }));
    await user.click(screen.getByRole('button', { name: 'Back' }));
    expect(screen.getByRole('checkbox', { name: 'Metrics' })).toBeChecked();
    expect(screen.getByRole('switch', { name: 'Editable' })).toBeChecked();
  });

  it('edits the operator defaults while retaining unrelated catalog policies', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        version: {
          behavior: { case: 'locked', value: { id: 'version-1', name: '4-17-0' } },
        },
        addOnOperators: {
          behavior: {
            case: 'locked',
            value: { items: [{ id: 'core', name: 'core', tenant: 'shared', project: 'platform' }] },
          },
        },
      },
    });
    const onUpdate = vi.fn((request: { object?: unknown }) => ({ object: request.object }));
    const { user } = renderWizard(item, { onClusterCatalogItemUpdate: onUpdate }, [CORE, METRICS]);

    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('checkbox', { name: 'Core' })).toBeChecked();
    await user.click(screen.getByRole('switch', { name: 'Locked' }));
    await user.click(screen.getByRole('checkbox', { name: 'Metrics' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Edit' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledOnce());
    const request = onUpdate.mock.calls[0][0] as {
      object?: { fields?: { version?: unknown; addOnOperators?: unknown }; metadata?: unknown };
      updateMask?: { paths?: string[] };
    };
    expect(request.object?.fields?.addOnOperators).toMatchObject({
      behavior: {
        case: 'editable',
        value: {
          defaultValue: { items: [{ id: 'core' }, { id: 'metrics' }] },
        },
      },
    });
    expect(request.object?.fields?.version).toMatchObject({
      behavior: { case: 'locked', value: { id: 'version-1' } },
    });
    expect(request.object?.metadata).toBeUndefined();
    expect(request.updateMask?.paths).not.toContain('metadata.tenant');
  });

  it('distinguishes same-name operators from different scopes in edit review', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      fields: {
        addOnOperators: {
          behavior: {
            case: 'locked',
            value: {
              items: [{ id: 'old-gpu', name: 'gpu', tenant: 'shared', project: 'platform' }],
            },
          },
        },
      },
    });
    const replacement = create(AddOnOperatorSchema, {
      id: 'new-gpu',
      metadata: { name: 'gpu', tenant: 'other', project: 'science' },
    });
    const { user } = renderWizard(item, {}, [replacement]);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(await screen.findByRole('button', { name: 'Remove gpu' }));
    const checkbox = screen.getByRole('checkbox', { name: 'gpu' });
    await waitFor(() => expect(checkbox).toBeEnabled());
    await user.click(checkbox);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('gpu (shared/platform, old-gpu)')).toBeInTheDocument();
    expect(screen.getByText('gpu (other/science, new-gpu)')).toBeInTheDocument();
  });

  it('stays on Review with entered values after a failed submit', async () => {
    const onCreate = vi.fn(() => {
      throw new ConnectError('boom', Code.Internal);
    });
    const { user } = renderWizard(undefined, { onClusterCatalogItemCreate: onCreate });

    await goToReview(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    expect(await screen.findByText('Failed to create resource')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Review and create' })).toBeInTheDocument();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('uses the same edit review summary as VM catalog items', async () => {
    const existingItem = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      template: { id: 'template-1' },
      published: true,
      fields: {},
    });
    const { user } = renderWizard(existingItem);

    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      await screen.findByRole('heading', { name: 'Review your changes before saving' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('No changes yet. Update a step to see a before-and-after summary here.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Edit' })).toBeEnabled();
  });

  it('prefills edit mode and submits an update without the template', async () => {
    const existingItem = create(ClusterCatalogItemSchema, {
      id: 'catalog-item-1',
      metadata: { name: 'existing-item', tenant: 'test-tenant' },
      title: 'Existing item',
      template: { id: 'template-1' },
      published: true,
      fields: {
        version: {
          behavior: {
            case: 'locked',
            value: { id: 'version-1', name: '4-17-0', tenant: 'shared' },
          },
        },
        network: {
          podCidr: {
            behavior: {
              case: 'editable',
              value: { defaultValue: '10.0.0.0/16' },
            },
          },
        },
      },
    });
    const onUpdate = vi.fn((req: { object?: unknown }) => ({
      object: { ...(req.object as object), id: 'catalog-item-1' },
    }));
    const { user } = renderWizard(existingItem, { onClusterCatalogItemUpdate: onUpdate });

    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('existing-item');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await waitFor(() =>
      expect(screen.getByPlaceholderText('Select a version')).toHaveValue('4.17.0'),
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.clear(screen.getByRole('textbox', { name: 'Pod CIDR' }));
    await user.type(screen.getByRole('textbox', { name: 'Pod CIDR' }), '10.1.0.0/16');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Edit' }));

    await waitFor(() => expect(onUpdate).toHaveBeenCalledTimes(1));
    const request = onUpdate.mock.calls[0][0] as {
      object?: { id?: string };
      updateMask?: { paths?: string[] };
    };
    expect(request.object?.id).toBe('catalog-item-1');
    expect(request.object).toMatchObject({
      fields: {
        version: {
          behavior: {
            case: 'locked',
            value: { id: 'version-1', name: '4-17-0', tenant: 'shared' },
          },
        },
      },
    });
    expect(request.updateMask?.paths).not.toContain('template');
    expect(request.updateMask?.paths).not.toContain('metadata.name');
    expect(request.updateMask?.paths).not.toContain('metadata.tenant');
    expect(mockNavigate).toHaveBeenCalledWith('/catalog/clusters/catalog-item-1');
  });
});
