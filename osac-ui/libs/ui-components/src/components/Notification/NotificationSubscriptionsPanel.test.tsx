import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen, waitFor, within } from '@testing-library/react';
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
    filter: string;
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
      filter: overrides.filter ?? 'this.spec.severity in [2, 3]',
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
  it('renders the fixture rows with a match summary', async () => {
    renderPanel([makeSubscription()]);

    expect(await screen.findByText('pagerduty-prod', {}, { timeout: 5000 })).toBeInTheDocument();
    expect(screen.getByText('https://hooks.example.com/abc')).toBeInTheDocument();
    expect(screen.getByText('Custom expression')).toBeInTheDocument();
    expect(screen.getByText('Active')).toBeInTheDocument();
    expect(screen.getByText('Delivered')).toBeInTheDocument();
  });

  it('demotes the raw CEL behind an expandable', async () => {
    const user = userEvent.setup();
    renderPanel([makeSubscription()]);

    const filter = await screen.findByText('this.spec.severity in [2, 3]');
    expect(filter).not.toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Show the filter (CEL)' }));
    await waitFor(() => expect(filter).toBeVisible());
  });

  it('summarizes a filter the wizard composed', async () => {
    renderPanel([
      makeSubscription({
        filter: 'this.spec.object.cluster.id == "prod-42" && this.spec.severity in [3]',
      }),
    ]);

    expect(await screen.findByText('Cluster prod-42 — failed only')).toBeInTheDocument();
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
    expect(await screen.findByText('Notification preference paused')).toBeInTheDocument();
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
    expect(await screen.findByText('Notification preference resumed')).toBeInTheDocument();
  });

  it('offers Delete as a normal action, not danger', async () => {
    const user = userEvent.setup();
    renderPanel([makeSubscription()]);

    await user.click(await screen.findByRole('button', { name: 'Actions for pagerduty-prod' }));
    const deleteItem = await screen.findByRole('menuitem', { name: 'Delete' });
    expect(deleteItem.closest('li')).not.toHaveClass('pf-m-danger');
  });

  it('keeps the delete-preference confirm danger', async () => {
    const user = userEvent.setup();
    renderPanel([makeSubscription()]);

    await user.click(await screen.findByRole('button', { name: 'Actions for pagerduty-prod' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));

    const dialog = await screen.findByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Delete' });
    expect(confirm).toHaveClass('pf-m-danger');
    expect(confirm).not.toHaveClass('pf-m-primary');
  });

  it('shows the empty state with an add call to action', async () => {
    renderPanel([]);

    expect(await screen.findByText('No preferences yet')).toBeInTheDocument();
    expect(screen.getAllByRole('link', { name: 'Add preference' })).toHaveLength(1);
  });
});
