import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { NotificationSubscriptionChannelType } from '@osac/types';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionWizard from './NotificationSubscriptionWizard';
import * as resourceApi from '../../api/use-resource';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
  };
});

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useCreateResource: vi.fn(),
}));

const fillDetails = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), 'pagerduty-prod');
  await user.type(
    screen.getByRole('textbox', { name: 'Webhook URL' }),
    'https://hooks.example.com/abc',
  );
};

const goToMatchStep = async (user: ReturnType<typeof userEvent.setup>) => {
  await fillDetails(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

describe('NotificationSubscriptionWizard', () => {
  const createRequest = {
    mutateAsync: vi.fn(),
    isPending: false,
    error: undefined,
    reset: vi.fn(),
  };

  beforeEach(() => {
    vi.resetAllMocks();
    mockNavigate.mockReset();
    vi.mocked(resourceApi.useCreateResource).mockReturnValue(createRequest as never);
  });

  it('renders the shell with a breadcrumb back to notifications', () => {
    renderWithProviders(<NotificationSubscriptionWizard />);

    expect(screen.getByRole('button', { name: 'Notifications' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Create notification rule' })).toBeInTheDocument();
  });

  it('blocks the Match step until at least one severity is selected', async () => {
    const user = userEvent.setup();
    renderWithProviders(<NotificationSubscriptionWizard />);

    await goToMatchStep(user);
    expect(screen.getByRole('checkbox', { name: 'Warning' })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      await screen.findAllByText('Select at least one severity or provide an advanced filter.'),
    ).not.toHaveLength(0);
    expect(screen.getByRole('button', { name: 'Next' })).toBeInTheDocument();
  });

  it('creates the rule with the selected severities as the filter', async () => {
    const user = userEvent.setup();
    createRequest.mutateAsync.mockResolvedValue({
      object: { id: 'sub-1' },
      signingSecret: 'whsec_test_123',
    });
    renderWithProviders(<NotificationSubscriptionWizard />);

    await goToMatchStep(user);
    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    await user.click(screen.getByRole('checkbox', { name: 'Critical' }));
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(
      await screen.findByRole('button', { name: 'Create notification rule' }),
    ).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    expect(createRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        metadata: { name: 'pagerduty-prod' },
        spec: {
          channel: {
            type: NotificationSubscriptionChannelType.WEBHOOK,
            target: 'https://hooks.example.com/abc',
          },
          filter: 'this.spec.severity in [2, 3]',
          paused: false,
        },
      },
    });
    expect(await screen.findByText('whsec_test_123')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'I saved it' }));
    expect(mockNavigate).toHaveBeenCalledWith('/notifications');
  });

  it('lets the advanced CEL filter override the severity selection', async () => {
    const user = userEvent.setup();
    createRequest.mutateAsync.mockResolvedValue({
      object: { id: 'sub-1' },
      signingSecret: 'whsec_test_456',
    });
    renderWithProviders(<NotificationSubscriptionWizard />);

    await goToMatchStep(user);
    await user.click(screen.getByRole('checkbox', { name: 'Warning' }));
    await user.click(screen.getByRole('button', { name: /Advanced filter/ }));
    await user.type(
      screen.getByRole('textbox', { name: 'Filter (CEL)' }),
      'this.spec.title.contains("quota")',
    );
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Create notification rule' }));

    expect(createRequest.mutateAsync).toHaveBeenCalledWith(
      expect.objectContaining({
        object: expect.objectContaining({
          spec: expect.objectContaining({ filter: 'this.spec.title.contains("quota")' }) as unknown,
        }) as unknown,
      }) as unknown,
    );
  });
});
