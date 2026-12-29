import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import {
  type NotificationSubscription,
  NotificationSubscriptionChannelType,
  type NotificationSubscriptionDelivery,
  NotificationSubscriptionDeliverySchema,
  NotificationSubscriptionDeliveryState,
  NotificationSubscriptionSchema,
  type NotificationSubscriptionsUpdateRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationSubscriptionsPanel from './NotificationSubscriptionsPanel';

const makeSubscription = (
  overrides: Partial<{
    paused: boolean;
    autoPaused: boolean;
  }> = {},
): NotificationSubscription =>
  create(NotificationSubscriptionSchema, {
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
      paused: overrides.paused ?? false,
    },
    status: {
      lastDeliveryStatus: 'delivered',
      autoPaused: overrides.autoPaused ?? false,
    },
  });

const makeDelivery = (
  id: string,
  state: NotificationSubscriptionDeliveryState,
  attemptCount: number,
): NotificationSubscriptionDelivery =>
  create(NotificationSubscriptionDeliverySchema, {
    id,
    metadata: {
      name: id,
      tenant: 'tenant1',
      creationTimestamp: create(TimestampSchema, { seconds: 1_700_000_000n }),
    },
    spec: {
      subscription: { id: 'sub-1' },
      event: { id: `event-${id}`, source: 'osac-test' },
    },
    status: {
      state,
      attemptCount,
      lastHttpStatus: state === NotificationSubscriptionDeliveryState.FAILED ? 500 : 200,
      lastError: state === NotificationSubscriptionDeliveryState.FAILED ? 'boom' : '',
      nextAttemptTime: '',
      firstFailureTime: '',
    },
  });

const renderPanel = (
  subscriptions: NotificationSubscription[],
  onUpdate?: (request: NotificationSubscriptionsUpdateRequest) => void,
  deliveries: NotificationSubscriptionDelivery[] = [],
) =>
  render(
    <TestProviders
      apiFixtures={{
        notificationSubscriptions: subscriptions,
        notificationSubscriptionDeliveries: deliveries,
      }}
      transportOverrides={{
        onNotificationSubscriptionUpdate: (request) => {
          onUpdate?.(request);
          return { object: request.object };
        },
      }}
    >
      <NotificationSubscriptionsPanel />
    </TestProviders>,
  );

describe('NotificationSubscriptionsPanel', () => {
  it('renders the fixture rows with an add-subscription link above the table', async () => {
    renderPanel([makeSubscription()]);

    expect(await screen.findByText('pagerduty-prod', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByText('https://hooks.example.com/abc')).toBeInTheDocument();
    expect(screen.getByText('this.spec.severity in [2, 3]')).toBeInTheDocument();
    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByText('Delivered')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Add subscription' })).toHaveAttribute(
      'href',
      '/notifications/subscriptions/create',
    );
  });

  it('links to the subscriptions wizard from the empty state', async () => {
    renderPanel([]);

    expect(await screen.findByText('No notification subscriptions yet')).toBeInTheDocument();
    expect(screen.getAllByRole('link', { name: 'Add subscription' })).toHaveLength(1);
    expect(screen.getByRole('link', { name: 'Add subscription' })).toHaveAttribute(
      'href',
      '/notifications/subscriptions/create',
    );
  });

  it('pauses an active subscription with an explicit updateMask', async () => {
    const user = userEvent.setup();
    const updates: NotificationSubscriptionsUpdateRequest[] = [];
    renderPanel([makeSubscription()], (request) => updates.push(request));

    await user.click(await screen.findByRole('button', { name: 'Actions for pagerduty-prod' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Pause' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.spec?.paused).toBe(true);
    expect(updates[0].updateMask?.paths).toEqual(['spec.paused']);
  });

  it('offers Resume for an auto-paused subscription and clears the pause', async () => {
    const user = userEvent.setup();
    const updates: NotificationSubscriptionsUpdateRequest[] = [];
    renderPanel([makeSubscription({ autoPaused: true })], (request) => updates.push(request));

    expect(await screen.findByText('Auto-paused')).toBeInTheDocument();

    await user.click(await screen.findByRole('button', { name: 'Actions for pagerduty-prod' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Resume' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.spec?.paused).toBe(false);
    expect(updates[0].updateMask?.paths).toEqual(['spec.paused']);
  });

  it('shows the empty state when no subscriptions exist', async () => {
    renderPanel([]);

    expect(await screen.findByText('No notification subscriptions yet')).toBeInTheDocument();
  });

  it('lists the deliveries of the selected subscription', async () => {
    const user = userEvent.setup();
    renderPanel([makeSubscription()], undefined, [
      makeDelivery('delivery-1', NotificationSubscriptionDeliveryState.DELIVERED, 1),
      makeDelivery('delivery-2', NotificationSubscriptionDeliveryState.FAILED, 3),
    ]);

    await user.click(await screen.findByRole('button', { name: 'Actions for pagerduty-prod' }));
    await user.click(await screen.findByRole('menuitem', { name: 'View deliveries' }));

    const dialog = await screen.findByRole('dialog', { name: /Deliveries — pagerduty-prod/ });
    expect(await within(dialog).findByText('Delivered')).toBeInTheDocument();
    expect(within(dialog).getByText('Failed')).toBeInTheDocument();
    // The failed row carries its attempts and HTTP status.
    expect(within(dialog).getByText('3')).toBeInTheDocument();
    expect(within(dialog).getByText('500')).toBeInTheDocument();
    expect(within(dialog).getByText('boom')).toBeInTheDocument();
  });
});
