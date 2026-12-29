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

  it('keeps Save disabled until the form is dirty', () => {
    renderDialog([]);

    const save = screen.getByRole('button', { name: 'Save' });
    expect(save).toBeDisabled();
  });

  it('rejects a structurally broken filter before submitting', async () => {
    const user = userEvent.setup();
    const updates: NotificationSubscriptionsUpdateRequest[] = [];
    renderDialog(updates);

    const filter = screen.getByRole('textbox', { name: 'Filter (CEL)' });
    await user.clear(filter);
    await user.type(filter, '((this.spec.severity == 2');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('Check the filter syntax. It must be a valid CEL expression.'),
    ).toBeInTheDocument();
    expect(updates).toHaveLength(0);
  });

  it('saves through the wire with only the target and filter masked', async () => {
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
    // channel.type never travels with the edit: it stays unspecified.
    expect(updates[0].object?.spec?.channel?.type).toBe(
      NotificationSubscriptionChannelType.UNSPECIFIED,
    );
    expect(updates[0].object?.spec?.channel?.target).toBe('https://hooks.example.com/def');
    expect(updates[0].object?.spec?.filter).toBe('this.spec.severity in [2, 3]');
    expect(updates[0].updateMask?.paths).toEqual(['spec.channel.target', 'spec.filter']);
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
    expect(updates[0].updateMask?.paths).toEqual(['spec.channel.target', 'spec.filter']);
  });
});
