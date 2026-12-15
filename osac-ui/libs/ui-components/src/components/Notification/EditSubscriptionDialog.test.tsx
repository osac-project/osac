import { create } from '@bufbuild/protobuf';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import userEvent from '@testing-library/user-event';

import {
  type NotificationSubscription,
  NotificationSubscriptionChannelType,
  NotificationSubscriptionSchema,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';
import { render, screen } from '@testing-library/react';

import EditSubscriptionDialog from './EditSubscriptionDialog';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useUpdateResource: vi.fn(),
}));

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
}) as NotificationSubscription;

describe('EditSubscriptionDialog', () => {
  const updateRequest = { mutateAsync: vi.fn(), isPending: false, error: null };

  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateRequest as never);
  });

  it('prefills the target and filter from the subscription', () => {
    render(
      <TestProviders>
        <EditSubscriptionDialog subscription={subscription} onClose={vi.fn()} />
      </TestProviders>,
    );

    expect(screen.getByRole('textbox', { name: 'Webhook URL' })).toHaveValue(
      'https://hooks.example.com/abc',
    );
    expect(screen.getByRole('textbox', { name: 'Filter (CEL)' })).toHaveValue(
      'this.spec.severity in [2, 3]',
    );
  });

  it('saves with the target and filter mask, carrying channel.type in the object', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    const onClose = vi.fn();

    render(
      <TestProviders>
        <EditSubscriptionDialog subscription={subscription} onClose={onClose} />
      </TestProviders>,
    );

    const target = screen.getByRole('textbox', { name: 'Webhook URL' });
    await user.clear(target);
    await user.type(target, 'https://hooks.example.com/def');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'sub-1',
        spec: {
          channel: { type: NotificationSubscriptionChannelType.WEBHOOK, target: 'https://hooks.example.com/def' },
          filter: 'this.spec.severity in [2, 3]',
        },
      },
      updateMask: { paths: ['spec.channel.target', 'spec.filter'] },
    });
    expect(onClose).toHaveBeenCalled();
  });
});
