import { create } from '@bufbuild/protobuf';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  NotificationKind,
  NotificationSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import NotificationDetailModal from './NotificationDetailModal';
import * as resourceApi from '../../api/use-resource';

const mockNavigate = vi.fn();

vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useNavigate: () => mockNavigate,
}));

vi.mock('../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/use-resource')>()),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
}));

const NOW_SECONDS = BigInt(Math.floor(Date.now() / 1000));

const inboxItem = create(NotificationSchema, {
  id: 'notif-event-1',
  metadata: {
    name: 'notif-event-1',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.EVENT,
    severity: NotificationSeverity.CRITICAL,
    type: 'osac.notification.quota.hard_limit',
    source: 'osac-quota',
    recipientId: 'user-1',
    scope: NotificationScope.UNSPECIFIED,
    title: 'Quota hard limit reached',
    description: 'Cluster quota exceeded.\nContact your administrator.',
    state: NotificationState.UNREAD,
    details: {},
  },
});

const clusterNotification = create(NotificationSchema, {
  id: 'notif-event-2',
  metadata: {
    name: 'notif-event-2',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.EVENT,
    severity: NotificationSeverity.WARNING,
    type: 'osac.notification.cluster.upgrade_failed',
    source: 'osac-fulfillment',
    recipientId: 'user-1',
    scope: NotificationScope.UNSPECIFIED,
    title: 'Cluster upgrade failed',
    description: 'The upgrade did not finish.',
    state: NotificationState.UNREAD,
    details: {},
    object: { object: { case: 'cluster', value: { id: 'cluster-1' } } },
  },
});

const announcement = create(NotificationSchema, {
  id: 'notif-announcement-1',
  metadata: {
    name: 'notif-announcement-1',
    tenant: 'tenant1',
    creationTimestamp: { seconds: NOW_SECONDS, nanos: 0 },
  },
  spec: {
    kind: NotificationKind.ANNOUNCEMENT,
    severity: NotificationSeverity.WARNING,
    type: 'osac.notification.announcement.broadcast',
    source: '',
    recipientId: '',
    scope: NotificationScope.TENANT,
    title: 'Planned maintenance',
    description: 'Saturday maintenance window.',
    state: NotificationState.UNSPECIFIED,
    details: {},
  },
});

describe('NotificationDetailModal', () => {
  const updateResource = {
    mutateAsync: vi.fn().mockResolvedValue({}),
    isPending: false,
    error: null,
    reset: vi.fn(),
  };
  const deleteResource = {
    mutate: vi.fn(),
    mutateAsync: vi.fn().mockResolvedValue({}),
    isPending: false,
    error: null,
    reset: vi.fn(),
  };

  beforeEach(() => {
    vi.resetAllMocks();
    mockNavigate.mockClear();
    updateResource.mutateAsync.mockResolvedValue({});
    deleteResource.mutateAsync.mockResolvedValue({});
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateResource as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteResource as never);
  });

  const renderModal = (notification = inboxItem, onClose = vi.fn()) =>
    render(
      <TestProviders>
        <NotificationDetailModal notification={notification} onClose={onClose} />
      </TestProviders>,
    );

  it('renders the description and metadata', () => {
    renderModal(announcement);

    expect(screen.getByRole('dialog', { name: /Planned maintenance/ })).toBeInTheDocument();
    expect(screen.getByText('Saturday maintenance window.')).toBeInTheDocument();
    expect(screen.getByText('Announcement')).toBeInTheDocument();
    expect(screen.getByText('Tenant')).toBeInTheDocument();
    expect(screen.getByText('Warning')).toBeInTheDocument();
  });

  it('preserves multi-line descriptions', () => {
    renderModal(inboxItem);

    const description = screen.getByText(
      (_, element) =>
        element?.tagName === 'P' &&
        element.textContent === 'Cluster quota exceeded.\nContact your administrator.',
    );
    expect(description).toBeInTheDocument();
  });

  it('navigates to the related resource from the Open link', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderModal(clusterNotification, onClose);

    await user.click(screen.getByRole('button', { name: 'Open cluster' }));

    expect(mockNavigate).toHaveBeenCalledWith('/clusters/cluster-1');
    expect(onClose).toHaveBeenCalled();
  });

  it('marks an unread inbox item as read from the footer', async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    renderModal(inboxItem, onClose);

    await user.click(screen.getByRole('button', { name: 'Mark as read' }));

    expect(updateResource.mutateAsync).toHaveBeenCalledWith({
      object: { id: 'notif-event-1', spec: { state: NotificationState.READ } },
      updateMask: { paths: ['spec.state'] },
    });
    expect(onClose).toHaveBeenCalled();
  });

  it('confirms before dismissing an inbox item', async () => {
    const user = userEvent.setup();
    renderModal(inboxItem);

    await user.click(screen.getByRole('button', { name: 'Dismiss' }));

    const dialog = await screen.findByRole('dialog', { name: /Dismiss notification?/ });
    expect(
      within(dialog).getByText('Dismiss this notification? It will be removed from your inbox.'),
    ).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Dismiss' }));

    expect(deleteResource.mutate).toHaveBeenCalledWith(
      { id: 'notif-event-1' },
      expect.objectContaining({ onSuccess: expect.any(Function) as unknown }) as unknown,
    );
  });
});
