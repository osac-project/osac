import { create } from '@bufbuild/protobuf';
import { TimestampSchema } from '@bufbuild/protobuf/wkt';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type Notification,
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import BroadcastsPanel from './BroadcastsPanel';
import * as resourceApi from '../../api/use-resource';

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useListAllResources: vi.fn(),
  useCreateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

const broadcast = create(NotificationSchema, {
  id: 'notification-1',
  metadata: {
    name: 'broadcast-me1234',
    tenant: 'shared',
    creationTimestamp: create(TimestampSchema, { seconds: 1_700_000_000n }),
  },
  spec: {
    kind: NotificationKind.ANNOUNCEMENT,
    severity: NotificationSeverity.WARNING,
    type: 'osac.notification.announcement.broadcast',
    scope: NotificationScope.PLATFORM,
    title: 'Maintenance window',
    description: 'Control plane upgrade on Sunday 02:00 UTC.',
  },
});

const mockList = (items: Notification[]) => {
  vi.mocked(resourceApi.useListAllResources).mockReturnValue({
    data: { items, total: items.length, size: items.length },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
};

describe('BroadcastsPanel', () => {
  const createRequest = { mutateAsync: vi.fn(), isPending: false, error: null };
  const deleteRequest = { mutate: vi.fn(), reset: vi.fn(), isPending: false, error: null };

  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(resourceApi.useCreateResource).mockReturnValue(createRequest as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteRequest as never);
  });

  it('renders the fixture rows', () => {
    mockList([broadcast]);

    render(
      <TestProviders session={{ role: 'admin' }}>
        <BroadcastsPanel />
      </TestProviders>,
    );

    expect(screen.getByText('Maintenance window')).toBeInTheDocument();
    expect(screen.getByText('Control plane upgrade on Sunday 02:00 UTC.')).toBeInTheDocument();
    expect(screen.getByText('Entire platform')).toBeInTheDocument();
    expect(screen.getByText('Warning')).toBeInTheDocument();
  });

  it('shows the empty state', () => {
    mockList([]);

    render(
      <TestProviders session={{ role: 'admin' }}>
        <BroadcastsPanel />
      </TestProviders>,
    );

    expect(screen.getByText('No broadcasts yet')).toBeInTheDocument();
  });

  it('dismisses a broadcast through the confirmation dialog', async () => {
    const user = userEvent.setup();
    mockList([broadcast]);

    render(
      <TestProviders session={{ role: 'admin' }}>
        <BroadcastsPanel />
      </TestProviders>,
    );

    await user.click(screen.getByRole('button', { name: 'Actions for Maintenance window' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    expect(deleteRequest.mutate).toHaveBeenCalledWith(
      { id: 'notification-1' },
      expect.objectContaining({ onSuccess: expect.any(Function) as unknown }) as unknown,
    );
  });
});
