import { create } from '@bufbuild/protobuf';
import { BinaryWriter, WireType } from '@bufbuild/protobuf/wire';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  AddOnOperatorReferenceListFieldPolicySchema,
  AddOnOperatorSchema,
  ClusterCatalogItemFieldsSchema,
  ClusterCatalogItemSchema,
  ClusterVersionReferenceFieldPolicySchema,
  ClusterVersionSchema,
  ClusterVersionState,
} from '@osac/types';

import ClusterCreateWizard from './ClusterCreateWizard';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const VERSION_ID = 'cluster-version-4-17';
const PULL_SECRET_ID = 'secret-pull-1';

// Every governed field is locked with a valid default value, so the only user
// input required to reach Review is the resource name on the General step —
// this exercises the full wizard shell (catalog selection, step navigation,
// submission, and error handling) without duplicating the per-field coverage
// already in the individual step tests.
const clusterCatalogItem = create(ClusterCatalogItemSchema, {
  id: 'catalog-cluster-1',
  metadata: { name: 'catalog-cluster-1' },
  title: 'Small CaaS cluster',
  description: 'A small OpenShift cluster',
  published: true,
  fields: {
    version: {
      behavior: { case: 'locked', value: { id: VERSION_ID, name: '4-17-0' } },
    },
    sshKey: { behavior: { case: 'locked', value: { name: 'tenant-ssh-key' } } },
    pullSecretSecret: {
      behavior: { case: 'locked', value: { id: PULL_SECRET_ID, name: 'my-pull-secret' } },
    },
    network: {
      podCidr: { behavior: { case: 'locked', value: '10.128.0.0/14' } },
      serviceCidr: { behavior: { case: 'locked', value: '172.30.0.0/16' } },
    },
    nodeSets: {
      behavior: {
        case: 'locked',
        value: {
          items: {
            worker: {
              size: 3,
              worker: {
                case: 'bareMetal',
                value: {
                  instanceType: { id: 'bm-1', name: 'standard' },
                },
              },
            },
          },
        },
      },
    },
    autoExternalIpAttachment: {
      behavior: { case: 'locked', value: false },
    },
    networkAttachment: {
      behavior: { case: 'locked', value: {} },
    },
  },
});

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
const ALT = create(AddOnOperatorSchema, {
  id: 'alt',
  title: 'Alternative',
  metadata: { name: 'alt', tenant: 'shared', project: 'platform' },
});
const defaultReference = { id: CORE.id, name: 'core', tenant: 'shared', project: 'platform' };
const lockedCatalogItem = create(ClusterCatalogItemSchema, {
  ...clusterCatalogItem,
  fields: create(ClusterCatalogItemFieldsSchema, {
    ...clusterCatalogItem.fields,
    addOnOperators: create(AddOnOperatorReferenceListFieldPolicySchema, {
      behavior: {
        case: 'locked',
        value: {
          items: [{ id: METRICS.id, name: 'metrics', tenant: 'shared', project: 'platform' }],
        },
      },
    }),
  }),
});
const editableCatalogItem = create(ClusterCatalogItemSchema, {
  ...clusterCatalogItem,
  fields: create(ClusterCatalogItemFieldsSchema, {
    ...clusterCatalogItem.fields,
    addOnOperators: create(AddOnOperatorReferenceListFieldPolicySchema, {
      behavior: { case: 'editable', value: { defaultValue: { items: [defaultReference] } } },
    }),
  }),
});
const editableDependentCatalogItem = create(ClusterCatalogItemSchema, {
  ...editableCatalogItem,
  fields: create(ClusterCatalogItemFieldsSchema, {
    ...editableCatalogItem.fields,
    addOnOperators: create(AddOnOperatorReferenceListFieldPolicySchema, {
      behavior: {
        case: 'editable',
        value: {
          defaultValue: {
            items: [{ id: METRICS.id, name: 'metrics', tenant: 'shared', project: 'platform' }],
          },
        },
      },
    }),
  }),
});
const lockedOperatorsEditableVersionCatalogItem = create(ClusterCatalogItemSchema, {
  ...lockedCatalogItem,
  fields: create(ClusterCatalogItemFieldsSchema, {
    ...lockedCatalogItem.fields,
    version: create(ClusterVersionReferenceFieldPolicySchema, {
      behavior: { case: 'editable', value: { defaultValue: { id: VERSION_ID, name: '4-17-0' } } },
    }),
  }),
});

const renderWizard = (onClosed = vi.fn()) =>
  renderWithProviders(<ClusterCreateWizard onClosed={onClosed} />, {
    apiFixtures: {
      clusterCatalogItems: [clusterCatalogItem],
      addOnOperators: [CORE, METRICS, ALT],
    },
    session: { role: 'tenant-user' },
  });

// The catalog card's selectable radio input does not currently expose an
// accessible name (see CatalogItemCard's selectableActionAriaLabel), so it is
// located by the id PatternFly derives from the catalog item id instead.
const clickCatalogItemCard = async (user: ReturnType<typeof renderWizard>['user']) => {
  await screen.findByText('catalog-cluster-1');
  const radio = document.getElementById('selectedCatalogItem-catalog-cluster-1');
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
  // Configuration, Networking, and Add-on operators: every governed field is locked with a
  // catalog default, so Next can be clicked without further input.
  for (let step = 0; step < 4; step += 1) {
    await user.click(await screen.findByRole('button', { name: 'Next' }));
  }
  await waitFor(() => {
    expect(screen.getByRole('button', { name: 'Create' })).toBeInTheDocument();
  });
};

const advanceToOperators = async (user: ReturnType<typeof renderWizard>['user']) => {
  for (let step = 0; step < 3; step += 1) {
    await user.click(await screen.findByRole('button', { name: 'Next' }));
  }
  await screen.findByRole('heading', { name: 'Add-on operators' });
};

describe('ClusterCreateWizard', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('starts on General without a catalog step for catalog launches', async () => {
    renderWithProviders(
      <ClusterCreateWizard catalogItem={clusterCatalogItem} onClosed={vi.fn()} />,
      {
        apiFixtures: { clusterCatalogItems: [clusterCatalogItem] },
        session: { role: 'tenant-user' },
      },
    );

    expect(await screen.findByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Catalog item' })).not.toBeInTheDocument();
  });

  it('submits the catalog-governed payload and navigates to the new cluster on success', async () => {
    const onClusterCreate = vi.fn((req: { object?: { metadata?: unknown; spec?: unknown } }) => ({
      object: { id: 'cluster-new-1', metadata: req.object?.metadata, spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [clusterCatalogItem] },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-cluster');
    await advanceThroughRemainingSteps(user);

    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(onClusterCreate).toHaveBeenCalledTimes(1);
    });
    const request = onClusterCreate.mock.calls[0][0];
    expect(request.object?.metadata).toMatchObject({ name: 'my-cluster' });
    expect(request.object?.spec).toMatchObject({
      catalogItem: { id: 'catalog-cluster-1' },
    });
    // Locked fields are governed entirely by the catalog item and must not be
    // re-sent by the client. `nodeSets` is a protobuf map field, so the wire
    // representation is an empty object rather than an absent property.
    expect(request.object?.spec).not.toHaveProperty('version');
    expect(request.object?.spec).not.toHaveProperty('pullSecretSecret');
    expect(
      Object.keys((request.object?.spec as { nodeSets?: object })?.nodeSets ?? {}),
    ).toHaveLength(0);

    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/clusters/cluster-new-1');
    });
  });

  it('shows a submission error on the review step without navigating away', async () => {
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [clusterCatalogItem] },
      transportOverrides: {
        onClusterCreate: () => {
          throw new ConnectError('Cluster quota exceeded', Code.ResourceExhausted);
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'my-cluster');
    await advanceThroughRemainingSteps(user);
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(screen.getByText('Cluster quota exceeded')).toBeInTheDocument();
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

    await screen.findByText('catalog-cluster-1');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(screen.getByText('Fix the highlighted errors before continuing.')).toBeInTheDocument();
  });

  it('shows locked catalog operators and dependencies and omits their override', async () => {
    const onClusterCreate = vi.fn((req: { object?: { spec?: unknown } }) => ({
      object: { id: 'locked-cluster', spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        clusterCatalogItems: [lockedCatalogItem],
        addOnOperators: [CORE, METRICS],
      },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'locked-cluster');
    expect(screen.queryByRole('heading', { name: 'Add-on operators' })).not.toBeInTheDocument();
    await advanceToOperators(user);
    expect(screen.getByText('These operators are locked by the catalog item.')).toBeInTheDocument();
    expect(await screen.findByRole('checkbox', { name: 'Metrics' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Metrics' })).toBeDisabled();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeDisabled();
    expect(screen.getByText('Required dependency')).toBeInTheDocument();
    expect(
      screen.queryByRole('textbox', { name: 'Search add-on operators' }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Metrics, Core')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onClusterCreate).toHaveBeenCalledOnce());
    expect(onClusterCreate.mock.calls[0][0].object?.spec).toMatchObject({
      catalogItem: { id: lockedCatalogItem.id },
      addOnOperators: [],
    });
  });

  it('replaces editable defaults with the complete final choice on Review and Create', async () => {
    const onClusterCreate = vi.fn((req: { object?: { spec?: unknown } }) => ({
      object: { id: 'editable-cluster', spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        clusterCatalogItems: [editableCatalogItem],
        addOnOperators: [CORE, ALT],
      },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'editable-cluster');
    await advanceToOperators(user);
    await user.click(await screen.findByRole('checkbox', { name: 'Alternative' }));
    await user.click(screen.getByRole('button', { name: 'Remove Core' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Alternative')).toBeInTheDocument();
    expect(screen.queryByText('Core')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onClusterCreate).toHaveBeenCalledOnce());
    expect(
      (onClusterCreate.mock.calls[0][0].object?.spec as { addOnOperators: { id: string }[] })
        .addOnOperators,
    ).toMatchObject([{ id: 'alt', name: 'alt', tenant: 'shared', project: 'platform' }]);
  });

  it('shows required dependencies for an editable catalog default', async () => {
    const onClusterCreate = vi.fn((req: { object?: { spec?: unknown } }) => ({
      object: { id: 'dependent-default-cluster', spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        clusterCatalogItems: [editableDependentCatalogItem],
        addOnOperators: [CORE, METRICS],
      },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'dependent-default-cluster');
    await advanceToOperators(user);
    expect(await screen.findByText('2 selected')).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Metrics' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeDisabled();
    expect(screen.getByText('Required by another selected operator')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove Core' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove Metrics' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Metrics, Core')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onClusterCreate).toHaveBeenCalledOnce());
    expect(
      (
        onClusterCreate.mock.calls[0][0].object?.spec as { addOnOperators: { id: string }[] }
      ).addOnOperators.map((reference) => reference.id),
    ).toEqual(['metrics']);
  });

  it('offers a version change for locked operators when the version is editable', async () => {
    const incompatibleMetrics = create(AddOnOperatorSchema, {
      ...METRICS,
      maxOcpVersion: '4.16.0',
    });
    const clusterVersion = create(ClusterVersionSchema, {
      id: VERSION_ID,
      metadata: { name: '4-17-0' },
      spec: { version: '4.17.0', state: ClusterVersionState.ACTIVE, enabled: true },
    });
    const { user } = renderWithProviders(
      <ClusterCreateWizard
        catalogItem={lockedOperatorsEditableVersionCatalogItem}
        onClosed={vi.fn()}
      />,
      {
        apiFixtures: {
          addOnOperators: [CORE, incompatibleMetrics],
          clusterVersions: [clusterVersion],
        },
        session: { role: 'tenant-user' },
      },
    );

    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'editable-version');
    await advanceToOperators(user);
    expect(
      await screen.findByText('Metrics is incompatible with OpenShift 4.17.0'),
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Metrics' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Change cluster version' }));
    expect(screen.getByRole('button', { name: 'Configuration' })).toHaveAttribute(
      'aria-current',
      'step',
    );
  });

  it('retries version lookup on the operator step before checking compatibility', async () => {
    const incompatibleMetrics = create(AddOnOperatorSchema, {
      ...METRICS,
      maxOcpVersion: '4.16.0',
    });
    const clusterVersion = create(ClusterVersionSchema, {
      id: VERSION_ID,
      metadata: { name: '4-17-0' },
      spec: { version: '4.17.0', state: ClusterVersionState.ACTIVE, enabled: true },
    });
    let attempts = 0;
    const { user } = renderWithProviders(
      <ClusterCreateWizard
        catalogItem={lockedOperatorsEditableVersionCatalogItem}
        onClosed={vi.fn()}
      />,
      {
        apiFixtures: { addOnOperators: [CORE, incompatibleMetrics] },
        transportOverrides: {
          onClusterVersionList: () => {
            attempts += 1;
            // Configuration and the operator step each read the active version list.
            if (attempts <= 2) {
              throw new ConnectError('version lookup unavailable', Code.Unavailable);
            }
            return { items: [clusterVersion], size: 1, total: 1 };
          },
        },
        session: { role: 'tenant-user' },
      },
    );

    await user.type(await screen.findByRole('textbox', { name: 'Name' }), 'retry-version');
    await advanceToOperators(user);
    expect(await screen.findByText('Could not load cluster version details')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(
      await screen.findByText('Metrics is incompatible with OpenShift 4.17.0'),
    ).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Metrics' })).toBeDisabled();
  });

  it('starts an unset policy empty and announces auto-included dependencies', async () => {
    const onClusterCreate = vi.fn((req: { object?: { spec?: unknown } }) => ({
      object: { id: 'cluster-with-operators', spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [clusterCatalogItem], addOnOperators: [CORE, METRICS] },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'cluster-with-operators');
    await advanceToOperators(user);
    expect(screen.getByText('0 selected')).toBeInTheDocument();
    await user.click(await screen.findByRole('checkbox', { name: 'Metrics' }));
    expect(screen.getByText('Added required operators: Core')).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Core' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Metrics, Core')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onClusterCreate).toHaveBeenCalledOnce());
    expect(
      (
        onClusterCreate.mock.calls[0][0].object?.spec as { addOnOperators: { id: string }[] }
      ).addOnOperators.map((ref) => ref.id),
    ).toEqual(['metrics', 'core']);
  });

  it('keeps a keyboard-selected operator across server search and pages', async () => {
    const operators = Array.from({ length: 11 }, (_, index) =>
      create(AddOnOperatorSchema, {
        id: `operator-${index}`,
        title: `Operator ${index}`,
        metadata: { name: `operator-${index}` },
      }),
    );
    const onClusterCreate = vi.fn((req: { object?: { spec?: unknown } }) => ({
      object: { id: 'paged-cluster', spec: req.object?.spec },
    }));
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [clusterCatalogItem], addOnOperators: operators },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'paged-cluster');
    await advanceToOperators(user);
    expect(await screen.findByRole('checkbox', { name: 'Operator 0' })).toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Operator 10' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next page' }));
    const last = await screen.findByRole('checkbox', { name: 'Operator 10' });
    last.focus();
    await user.keyboard('[Space]');
    expect(last).toBeChecked();
    await user.type(screen.getByRole('textbox', { name: 'Search add-on operators' }), 'Operator 0');
    expect(await screen.findByRole('checkbox', { name: 'Operator 0' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Remove Operator 10' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Operator 10')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(onClusterCreate).toHaveBeenCalledOnce());
    expect(
      (
        onClusterCreate.mock.calls[0][0].object?.spec as { addOnOperators: { id: string }[] }
      ).addOnOperators.map((ref) => ref.id),
    ).toEqual(['operator-10']);
  });

  it('retains editable defaults through a failed operator read and retry', async () => {
    let attempts = 0;
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [editableCatalogItem], addOnOperators: [CORE] },
      transportOverrides: {
        onAddOnOperatorList: () => {
          attempts += 1;
          if (attempts === 1) {
            throw new ConnectError('operator list unavailable', Code.Unavailable);
          }
          return { items: [CORE], size: 1, total: 1 };
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'retry-order');
    await advanceToOperators(user);
    expect(await screen.findByText('Could not load add-on operators')).toBeInTheDocument();
    expect(await screen.findByText(/^core$/i)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('checkbox', { name: 'Core' })).toBeChecked();
    expect(screen.getByRole('button', { name: /Remove core/i })).toBeInTheDocument();
  });

  it('blocks removal of every editable default until the explicit-empty API is available', async () => {
    const onClusterCreate = vi.fn();
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: {
        clusterCatalogItems: [editableCatalogItem],
        addOnOperators: [CORE],
      },
      transportOverrides: { onClusterCreate: onClusterCreate as never },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'empty-choice');
    await advanceToOperators(user);
    await user.click(await screen.findByRole('button', { name: 'Remove Core' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('No operators selected')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(
      await screen.findByText(/This empty operator selection cannot be applied yet/),
    ).toBeInTheDocument();
    expect(document.activeElement).toHaveTextContent(
      'This empty operator selection cannot be applied yet',
    );
    expect(onClusterCreate).not.toHaveBeenCalled();
  });

  it('shows an operator field violation beside the retained draft after Create fails', async () => {
    const violation = new BinaryWriter()
      .tag(1, WireType.LengthDelimited)
      .string('object.spec.add_on_operators[0]')
      .tag(2, WireType.LengthDelimited)
      .string('Operator is unavailable')
      .finish();
    const details = new BinaryWriter().tag(1, WireType.LengthDelimited).bytes(violation).finish();
    const error = new ConnectError('Invalid operator selection', Code.InvalidArgument);
    error.details.push({ type: 'google.rpc.BadRequest', value: details });
    const { user } = renderWithProviders(<ClusterCreateWizard onClosed={vi.fn()} />, {
      apiFixtures: { clusterCatalogItems: [clusterCatalogItem], addOnOperators: [ALT] },
      transportOverrides: {
        onClusterCreate: () => {
          throw error;
        },
      },
      session: { role: 'tenant-user' },
    });

    await selectCatalogItemAndFillName(user, 'invalid-operator');
    await advanceToOperators(user);
    await user.click(await screen.findByRole('checkbox', { name: 'Alternative' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(await screen.findByText('Invalid operator selection')).toBeInTheDocument();
    expect(document.activeElement).toHaveTextContent('Invalid operator selection');
    await user.click(screen.getByRole('button', { name: 'Back' }));
    expect(await screen.findByText('Operator is unavailable')).toBeInTheDocument();
    const alternative = screen.getByRole('checkbox', { name: 'Alternative' });
    expect(alternative).toBeChecked();
    expect(alternative).toHaveAttribute('aria-invalid', 'true');
    expect(alternative).toHaveAccessibleDescription(/Operator is unavailable/);
  });
});
