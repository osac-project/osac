import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import {
  type NotificationSubscription,
  NotificationSubscriptionChannelType,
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

const renderPanel = (
  subscriptions: NotificationSubscription[],
  onUpdate?: (request: NotificationSubscriptionsUpdateRequest) => void,
) =>
  render(
    <TestProviders
      apiFixtures={{ notificationSubscriptions: subscriptions }}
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
  it('renders the fixture rows', async () => {
    renderPanel([makeSubscription()]);

    expect(await screen.findByText('pagerduty-prod', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByText('https://hooks.example.com/abc')).toBeInTheDocument();
    expect(screen.getByText('this.spec.severity in [2, 3]')).toBeInTheDocument();
    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByText('Delivered')).toBeInTheDocument();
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

  it('shows the empty state with a create call to action', async () => {
    renderPanel([]);

    expect(await screen.findByText('No notification rules yet')).toBeInTheDocument();
    expect(screen.getAllByRole('button', { name: 'Create notification rule' })).toHaveLength(2);
  });
});
