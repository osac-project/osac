import { create } from '@bufbuild/protobuf';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';

import {
  NotificationSubscriptionChannelType,
  NotificationSubscriptionSchema,
  type NotificationSubscriptionsUpdateRequest,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import EditSubscriptionDialog from './EditSubscriptionDialog';

const subscription = create(NotificationSubscriptionSchema, {
  id: 'sub-1',
  metadata: { name: 'pagerduty-prod', tenant: 'tenant1' },
  spec: {
    channel: {
      type: NotificationSubscriptionChannelType.WEBHOOK,
      target: 'https://hooks.example.com/abc',
    },
    filter: 'this.spec.severity in [2, 3]',
    paused: false,
  },
});

const renderDialog = (
  updates: NotificationSubscriptionsUpdateRequest[],
  onClose: () => void = vi.fn(),
) =>
  render(
    <TestProviders
      apiFixtures={{ notificationSubscriptions: [subscription] }}
      transportOverrides={{
        onNotificationSubscriptionUpdate: (request) => {
          updates.push(request);
          return { object: request.object };
        },
      }}
    >
      <EditSubscriptionDialog subscription={subscription} onClose={onClose} />
    </TestProviders>,
  );

describe('EditSubscriptionDialog', () => {
  it('prefills the target and filter from the subscription', () => {
    renderDialog([]);

    expect(screen.getByRole('textbox', { name: 'Webhook URL' })).toHaveValue(
      'https://hooks.example.com/abc',
    );
    expect(screen.getByRole('textbox', { name: 'Filter (CEL)' })).toHaveValue(
      'this.spec.severity in [2, 3]',
    );
  });

  it('saves through the wire with the target and filter mask, carrying channel.type in the object', async () => {
    const user = userEvent.setup();
    const updates: NotificationSubscriptionsUpdateRequest[] = [];
    const onClose = vi.fn();

    renderDialog(updates, onClose);

    const target = screen.getByRole('textbox', { name: 'Webhook URL' });
    await user.clear(target);
    await user.type(target, 'https://hooks.example.com/def');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.id).toBe('sub-1');
    expect(updates[0].object?.spec?.channel?.type).toBe(
      NotificationSubscriptionChannelType.WEBHOOK,
    );
    expect(updates[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/def');
    expect(updates[0].object?.spec?.filter).toBe('this.spec.severity in [2, 3]');
    expect(updates[0].updateMask?.paths).toEqual([
      'spec.channel.type',
      'spec.channel.target',
      'spec.filter',
    ]);
    expect(onClose).toHaveBeenCalled();
  });

  it('sends the trimmed filter only, without touching other spec fields', async () => {
    const user = userEvent.setup();
    const updates: NotificationSubscriptionsUpdateRequest[] = [];

    renderDialog(updates);

    const filter = screen.getByRole('textbox', { name: 'Filter (CEL)' });
    fireEvent.change(filter, { target: { value: 'this.spec.severity in [3]' } });
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() => expect(updates).toHaveLength(1));
    expect(updates[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/abc');
    expect(updates[0].object?.spec?.filter).toBe('this.spec.severity in [3]');
    expect(updates[0].updateMask?.paths).toEqual([
      'spec.channel.type',
      'spec.channel.target',
      'spec.filter',
    ]);
  });
});

describe('EditSubscriptionDialog filter syntax', () => {
  it('blocks a structurally broken CEL filter inline and does not submit', async () => {
    const updates: NotificationSubscriptionsUpdateRequest[] = [];

    renderDialog(updates);

    const filter = screen.getByRole('textbox', { name: 'Filter (CEL)' });
    fireEvent.change(filter, { target: { value: 'this.spec.severity in [' } });
    fireEvent.blur(filter);

    expect(
      await screen.findByText('Check the filter syntax. It must be a valid CEL expression.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    expect(updates).toHaveLength(0);
  });
});
