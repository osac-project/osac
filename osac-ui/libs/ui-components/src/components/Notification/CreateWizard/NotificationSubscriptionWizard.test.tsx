import { Link } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ClusterSchema,
  type NotificationSubscription,
  NotificationSubscriptionChannelType,
  NotificationSubscriptions,
  type NotificationSubscriptionsCreateRequest,
} from '@osac/types';
import { type MockApiFixtures } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders, renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionWizard from './NotificationSubscriptionWizard';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

const SIGNING_SECRET = 'test-signing-secret';

const makeCluster = (id: string, name: string) => create(ClusterSchema, { id, metadata: { name } });

const seedPermissions = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(['permissions', NotificationSubscriptions.typeName, 'Create'], {
    object: { status: { allowed: true } },
  });
  return queryClient;
};

const renderWizard = (
  createRequests: NotificationSubscriptionsCreateRequest[] = [],
  createResponse?: (
    request: NotificationSubscriptionsCreateRequest,
  ) =>
    | { object?: NotificationSubscription; signingSecret: string }
    | Promise<{ object?: NotificationSubscription; signingSecret: string }>,
  fixtures: MockApiFixtures = {},
) =>
  renderWithProviders(<NotificationSubscriptionWizard />, {
    session: { role: 'tenant-admin', tenantId: 'tenant-1' },
    queryClient: seedPermissions(),
    apiFixtures: fixtures,
    transportOverrides: {
      onNotificationSubscriptionCreate: (request) => {
        createRequests.push(request);
        return (
          createResponse?.(request) ?? { object: request.object, signingSecret: SIGNING_SECRET }
        );
      },
    },
  });

const fillDetails = async (
  user: ReturnType<typeof userEvent.setup>,
  name = 'pagerduty-prod',
  target = 'https://hooks.example.com/abc',
) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), name);
  await user.type(screen.getByRole('textbox', { name: 'Webhook URL' }), target);
};

const goToMatchStep = async (user: ReturnType<typeof userEvent.setup>) => {
  await fillDetails(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

const selectCategory = async (user: ReturnType<typeof userEvent.setup>, optionName: string) => {
  await user.click(screen.getByRole('button', { name: /^Category/ }));
  await user.click(await screen.findByRole('option', { name: optionName }));
};

const goToReviewStep = async (user: ReturnType<typeof userEvent.setup>) => {
  await goToMatchStep(user);
  await selectCategory(user, 'Virtual machines');
  await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
  await user.click(screen.getByRole('checkbox', { name: 'Critical' }));
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

describe('NotificationSubscriptionWizard', () => {
  beforeEach(() => {
    mockNavigate.mockClear();
  });

  it('renders the shell with a breadcrumb back to notifications', () => {
    renderWizard();

    expect(screen.getByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Notification subscriptions' })).toBeInTheDocument();
  });

  it('states the webhook destination once, on the field helper', () => {
    renderWizard();

    expect(
      screen.getByText('An https endpoint that receives the webhook POST.'),
    ).toBeInTheDocument();
    expect(screen.queryByText('POST JSON to your endpoint.')).not.toBeInTheDocument();
  });

  it('offers the three mutually exclusive match modes', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);

    const category = screen.getByRole('radio', { name: 'Category' });
    const resource = screen.getByRole('radio', { name: 'Specific resource' });
    const custom = screen.getByRole('radio', { name: 'Custom expression (CEL)' });
    expect(category).toBeChecked();
    expect(resource).not.toBeChecked();
    expect(custom).not.toBeChecked();
  });

  it('blocks the Applies to step until a category is picked', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Pick a category.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Next' })).toBeInTheDocument();
  });

  it('requires a resource type and resource in resource mode', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Specific resource' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Pick a resource type.')).toBeInTheDocument();
    expect(screen.queryByText('Pick a resource.')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /^Resource type/ }));
    await user.click(await screen.findByRole('option', { name: 'Cluster' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Pick a resource.')).toBeInTheDocument();
    expect(screen.getByRole('checkbox', { name: 'Warning' })).toBeInTheDocument();
  });

  it('hides the severity checkboxes in custom mode', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    expect(screen.getByRole('checkbox', { name: 'Warning' })).toBeInTheDocument();

    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));

    expect(screen.queryByRole('checkbox', { name: 'Info' })).not.toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Warning' })).not.toBeInTheDocument();
    expect(screen.queryByRole('checkbox', { name: 'Critical' })).not.toBeInTheDocument();
  });

  it('blocks an empty custom expression', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Enter a CEL expression.')).toBeInTheDocument();
  });

  it('keeps an overlong custom expression on the Applies to step', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));
    const expression = screen.getByRole('textbox', { name: 'Custom expression (CEL)' });
    fireEvent.change(expression, { target: { value: 'x'.repeat(2049) } });
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Filter must be at most 2048 characters.')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Custom expression (CEL)' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
  });

  it('inserts an example template into the expression', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));
    await user.click(screen.getByRole('button', { name: 'CEL cheat sheet' }));
    await user.click(await screen.findByRole('button', { name: 'this.spec.severity in [2, 3]' }));

    expect(screen.getByRole('textbox', { name: 'Custom expression (CEL)' })).toHaveValue(
      'this.spec.severity in [2, 3]',
    );
  });

  it('saves a category subscription and shows the returned secret', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await goToReviewStep(user);

    expect(await screen.findByText('Virtual machines — Warning, Critical')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.metadata?.name).toBe('pagerduty-prod');
    expect(createRequests[0].object?.spec?.channel?.type).toBe(
      NotificationSubscriptionChannelType.WEBHOOK,
    );
    expect(createRequests[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/abc');
    expect(createRequests[0].object?.spec?.filter).toBe(
      'this.spec.object.compute_instance.id != "" && this.spec.severity in [2, 3]',
    );
    expect(createRequests[0].object?.spec?.paused).toBe(false);
    expect(await screen.findByDisplayValue(SIGNING_SECRET)).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'I saved it' }));
    expect(mockNavigate).toHaveBeenCalledWith('/notifications?tab=subscriptions');
  });

  it('shows the composed filter in an expandable on the review step', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToReviewStep(user);

    expect(await screen.findByText('Virtual machines — Warning, Critical')).toBeInTheDocument();
    const filter = screen.getByText(
      'this.spec.object.compute_instance.id != "" && this.spec.severity in [2, 3]',
    );
    expect(filter).not.toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Show the filter (CEL)' }));
    await waitFor(() => expect(filter).toBeVisible());
  });

  it('saves a specific-resource subscription', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests, undefined, { clusters: [makeCluster('prod-42', 'prod-42')] });

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Specific resource' }));
    await user.click(screen.getByRole('button', { name: /^Resource type/ }));
    await user.click(await screen.findByRole('option', { name: 'Cluster' }));
    await waitFor(() => {
      expect(screen.getByLabelText('Resource')).not.toBeDisabled();
    });
    await user.click(screen.getByLabelText('Resource'));
    await user.click(await screen.findByRole('option', { name: 'prod-42' }));
    await user.click(screen.getByRole('checkbox', { name: 'Critical' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Cluster prod-42 — failed only')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.spec?.filter).toBe(
      'this.spec.object.cluster.id == "prod-42" && this.spec.severity in [3]',
    );
  });

  it('saves a custom expression verbatim', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await goToMatchStep(user);
    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));
    await user.type(
      screen.getByRole('textbox', { name: 'Custom expression (CEL)' }),
      'this.spec.title.contains("quota")',
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByText('Custom expression')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.spec?.filter).toBe('this.spec.title.contains("quota")');
  });

  it('trims user-entered values through the shared fields', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await fillDetails(user, '  pagerduty-prod  ', '  https://hooks.example.com/abc  ');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await selectCategory(user, 'Clusters');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.metadata?.name).toBe('pagerduty-prod');
    expect(createRequests[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/abc');
    expect(createRequests[0].object?.spec?.filter).toBe('this.spec.object.cluster.id != ""');
  });

  it('shows the server error when the save RPC fails', async () => {
    const user = userEvent.setup();
    renderWizard([], () => {
      throw new ConnectError('webhook is unreachable', Code.Unavailable);
    });

    await goToReviewStep(user);
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('Unable to save the notification subscription'),
    ).toBeInTheDocument();
    expect(await screen.findByText(/webhook is unreachable/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'I saved it' })).toBeNull();
  });

  it('blocks leaving while the save is in flight and releases it when it settles', async () => {
    const user = userEvent.setup();
    let resolveCreate: (response: { signingSecret: string }) => void = () => {};
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    render(
      <TestProviders
        session={{ role: 'tenant-admin', tenantId: 'tenant-1' }}
        queryClient={seedPermissions()}
        routerEntries={['/notifications/subscriptions/create']}
        transportOverrides={{
          onNotificationSubscriptionCreate: (request) => {
            createRequests.push(request);
            return new Promise<{ object?: NotificationSubscription; signingSecret: string }>(
              (resolve) => {
                resolveCreate = resolve;
              },
            );
          },
        }}
      >
        <Link to="/notifications">Leave the wizard</Link>
        <NotificationSubscriptionWizard />
      </TestProviders>,
    );

    await goToReviewStep(user);
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(createRequests).toHaveLength(1));

    await user.click(screen.getByRole('link', { name: 'Leave the wizard' }));
    expect(await screen.findByText('Saving in progress')).toBeInTheDocument();

    act(() => {
      resolveCreate({ signingSecret: SIGNING_SECRET });
    });
    expect(await screen.findByDisplayValue(SIGNING_SECRET)).toBeInTheDocument();
    expect(screen.queryByText('Saving in progress')).toBeNull();
    expect(mockNavigate).not.toHaveBeenCalled();
  });

  it('shows the incomplete prompt instead of a broken summary after a nav jump', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToReviewStep(user);

    await user.click(screen.getByRole('button', { name: 'Applies to' }));
    await user.click(screen.getByRole('radio', { name: 'Custom expression (CEL)' }));
    await user.click(screen.getByRole('button', { name: 'Review' }));

    expect(
      await screen.findByText(
        'This step is incomplete. Go back to Applies to and finish it to review the filter.',
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Show the filter (CEL)' })).toBeNull();
  });
});
