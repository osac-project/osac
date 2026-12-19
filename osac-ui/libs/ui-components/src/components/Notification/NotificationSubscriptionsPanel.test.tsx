import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type NotificationSubscription,
  NotificationSubscriptionChannelType,
  NotificationSubscriptionSchema,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionsPanel from './NotificationSubscriptionsPanel';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useListResource: vi.fn(),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

const subscription = create(NotificationSubscriptionSchema, {
  id: 'sub-1',
  metadata: {
    name: 'pagerduty-prod',
    tenant: 'tenant1',
    creationTimestamp: create(TimestampSchema, { seconds: 1_700_000_000n }),
  },
  spec: {
    channel: {
      type: NotificationSubscriptionChannelType.WEBHOOK,
      target: 'https://hooks.example.com/abc',
    },
    filter: 'this.spec.severity in [2, 3]',
    paused: false,
  },
  status: { lastDeliveryStatus: 'delivered', autoPaused: false },
});

const mockList = (items: NotificationSubscription[], total = items.length) => {
  vi.mocked(resourceApi.useListResource).mockReturnValue({
    data: { items, total, size: items.length },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
};

describe('NotificationSubscriptionsPanel', () => {
  const updateRequest = { mutate: vi.fn(), isPending: false };
  const deleteRequest = { mutate: vi.fn(), reset: vi.fn(), isPending: false, error: null };

  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateRequest as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteRequest as never);
  });

  it('renders the fixture rows', () => {
    mockList([subscription]);

    render(
      <TestProviders>
        <NotificationSubscriptionsPanel />
      </TestProviders>,
    );

    expect(screen.getByText('pagerduty-prod')).toBeInTheDocument();
    expect(screen.getByText('https://hooks.example.com/abc')).toBeInTheDocument();
    expect(screen.getByText('this.spec.severity in [2, 3]')).toBeInTheDocument();
    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByText('delivered')).toBeInTheDocument();
  });

  it('pauses the subscription with an explicit updateMask', async () => {
    const user = userEvent.setup();
    mockList([subscription]);

    render(
      <TestProviders>
        <NotificationSubscriptionsPanel />
      </TestProviders>,
    );

    await user.click(screen.getByRole('button', { name: 'Actions for pagerduty-prod' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Pause' }));

    expect(updateRequest.mutate).toHaveBeenCalledWith(
      {
        object: { id: 'sub-1', spec: { paused: true } },
        updateMask: { paths: ['spec.paused'] },
      },
      expect.objectContaining({
        onSuccess: expect.any(Function) as unknown,
        onError: expect.any(Function) as unknown,
      }),
    );
  });

  it('hides create and row actions except deliveries in readOnly mode', async () => {
    const user = userEvent.setup();
    mockList([subscription]);

    render(
      <TestProviders>
        <NotificationSubscriptionsPanel readOnly />
      </TestProviders>,
    );

    expect(
      screen.queryByRole('button', { name: 'Create notification rule' }),
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Actions for pagerduty-prod' }));
    expect(await screen.findByRole('menuitem', { name: 'View deliveries' })).toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Edit' })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Pause' })).not.toBeInTheDocument();
    expect(screen.queryByRole('menuitem', { name: 'Delete' })).not.toBeInTheDocument();
  });

  it('shows the empty state with a create call to action', () => {
    mockList([]);

    render(
      <TestProviders>
        <NotificationSubscriptionsPanel />
      </TestProviders>,
    );

    expect(screen.getByText('No notification rules yet')).toBeInTheDocument();
    // Top-right create button and the empty-state call to action.
    expect(screen.getAllByRole('button', { name: 'Create notification rule' })).toHaveLength(2);
  });
});
