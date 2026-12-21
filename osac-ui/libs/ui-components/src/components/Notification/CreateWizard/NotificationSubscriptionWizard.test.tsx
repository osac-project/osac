import { Code, ConnectError } from '@connectrpc/connect';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  NotificationSubscriptionChannelType,
  type NotificationSubscriptionsCreateRequest,
} from '@osac/types';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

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

const renderWizard = (
  createRequests: NotificationSubscriptionsCreateRequest[] = [],
  createResponse?: (request: NotificationSubscriptionsCreateRequest) => {
    object?: NotificationSubscriptionsCreateRequest['object'];
    signingSecret: string;
  },
) =>
  renderWithProviders(<NotificationSubscriptionWizard />, {
    session: { role: 'tenant-admin', tenantId: 'tenant-1' },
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

const goToReviewStep = async (user: ReturnType<typeof userEvent.setup>) => {
  await goToMatchStep(user);
  await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

describe('NotificationSubscriptionWizard', () => {
  it('renders the shell with a breadcrumb back to notifications', () => {
    renderWizard();

    expect(screen.getByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Create notification rule' })).toBeInTheDocument();
  });

  it('blocks the Match step until at least one severity is selected', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    expect(screen.getByRole('checkbox', { name: 'Warning' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      await screen.findAllByText('Select at least one severity or provide an advanced filter.'),
    ).not.toHaveLength(0);
    expect(screen.getByRole('button', { name: 'Next' })).toBeInTheDocument();
  });

  it('keeps an overlong advanced filter on the Match step', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('button', { name: /Advanced filter/ }));
    const filter = screen.getByRole('textbox', { name: 'Filter (CEL)' });
    fireEvent.change(filter, { target: { value: 'x'.repeat(2049) } });
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByText('Filter must be at most 2048 characters.')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Filter (CEL)' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Create notification rule' })).toBeNull();
  });

  it('keeps the advanced filter open and populated when returning to Match', async () => {
    const user = userEvent.setup();
    renderWizard();

    await goToMatchStep(user);
    await user.click(screen.getByRole('button', { name: /Advanced filter/ }));
    await user.type(
      screen.getByRole('textbox', { name: 'Filter (CEL)' }),
      'this.spec.title.contains("quota")',
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Back' }));

    const filter = await screen.findByRole('textbox', { name: 'Filter (CEL)' });
    expect(filter).toHaveValue('this.spec.title.contains("quota")');
  });

  it('creates the rule through the Connect transport and shows the returned secret', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await goToMatchStep(user);
    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    await user.click(screen.getByRole('checkbox', { name: 'Critical' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      await screen.findByRole('button', { name: 'Create notification rule' }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.metadata?.name).toBe('pagerduty-prod');
    expect(createRequests[0].object?.spec?.channel?.type).toBe(
      NotificationSubscriptionChannelType.WEBHOOK,
    );
    expect(createRequests[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/abc');
    expect(createRequests[0].object?.spec?.filter).toBe('this.spec.severity in [2, 3]');
    expect(createRequests[0].object?.spec?.paused).toBe(false);
    expect(await screen.findByDisplayValue(SIGNING_SECRET)).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'I saved it' }));
    expect(mockNavigate).toHaveBeenCalledWith('/notifications?tab=rules');
  });

  it('trims user-entered values through the shared fields', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await fillDetails(user, '  pagerduty-prod  ', '  https://hooks.example.com/abc  ');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.metadata?.name).toBe('pagerduty-prod');
    expect(createRequests[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/abc');
  });

  it('uses an advanced CEL filter instead of the severity selection', async () => {
    const user = userEvent.setup();
    const createRequests: NotificationSubscriptionsCreateRequest[] = [];
    renderWizard(createRequests);

    await goToMatchStep(user);
    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    await user.click(screen.getByRole('button', { name: /Advanced filter/ }));
    await user.type(
      screen.getByRole('textbox', { name: 'Filter (CEL)' }),
      'this.spec.title.contains("quota")',
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    await waitFor(() => expect(createRequests).toHaveLength(1));
    expect(createRequests[0].object?.spec?.filter).toBe('this.spec.title.contains("quota")');
  });

  it('shows the server error when the create RPC fails', async () => {
    const user = userEvent.setup();
    renderWizard([], () => {
      throw new ConnectError('webhook is unreachable', Code.Unavailable);
    });

    await goToReviewStep(user);
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    expect(await screen.findByText('Unable to create the notification rule')).toBeInTheDocument();
    expect(await screen.findByText(/webhook is unreachable/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'I saved it' })).toBeNull();
  });

  it('reports a create response that omits the signing secret', async () => {
    const user = userEvent.setup();
    renderWizard([], (request) => ({ object: request.object, signingSecret: '' }));

    await goToReviewStep(user);
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    expect(
      await screen.findByText('The server did not return a signing secret for this rule.'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'I saved it' })).toBeNull();
  });
});
