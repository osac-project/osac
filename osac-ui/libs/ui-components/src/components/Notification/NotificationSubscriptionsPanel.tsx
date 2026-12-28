import { useState } from 'react';
import { EmptyState, EmptyStateBody, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type NotificationSubscription, NotificationSubscriptions } from '@osac/types';
import {
  useDeleteResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import EditSubscriptionDialog from './EditSubscriptionDialog';
import NotificationDeliveriesModal from './NotificationDeliveriesModal';

const SubscriptionStatusLabel = ({ subscription }: { subscription: NotificationSubscription }) => {
  const { t } = useTranslation();
  if (subscription.status?.autoPaused) {
    return <ResourceStatusLabel status="failed" text={t('Auto-paused')} isCompact />;
  }
  if (subscription.spec?.paused) {
    return <ResourceStatusLabel status="unspecified" text={t('Paused')} isCompact />;
  }
  return <ResourceStatusLabel status="ready" text={t('Active')} isCompact />;
};

const LastDeliveryLabel = ({ status }: { status: string | undefined }) => {
  const { t } = useTranslation();
  if (!status) {
    return <>—</>;
  }
  const normalized = status.toLowerCase();
  if (normalized === 'failed') {
    return <ResourceStatusLabel status="failed" text={t('Failed')} isCompact />;
  }
  if (normalized === 'delivered') {
    return <ResourceStatusLabel status="ready" text={t('Delivered')} isCompact />;
  }
  return <ResourceStatusLabel status="unspecified" text={t('Unspecified')} isCompact />;
};

const NotificationSubscriptionsPanel = () => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [editing, setEditing] = useState<NotificationSubscription>();
  const [deliveriesFor, setDeliveriesFor] = useState<NotificationSubscription>();
  const [deleting, setDeleting] = useState<NotificationSubscription>();

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();
  const { data, isLoading, isPlaceholderData, error } = useListResource(NotificationSubscriptions, {
    limit,
    offset,
  });
  const updateSubscription = useUpdateResource(NotificationSubscriptions);
  const deleteSubscription = useDeleteResource(NotificationSubscriptions);

  const subscriptions = data?.items ?? [];
  const total = data?.total ?? 0;
  const isListLoading = isLoading || isPlaceholderData;
  const showEmptyState = !isLoading && !error && subscriptions.length === 0;

  const togglePaused = (subscription: NotificationSubscription) => {
    const isPaused = subscription.spec?.paused || subscription.status?.autoPaused;
    const paused = !isPaused;
    updateSubscription.mutate(
      { object: { id: subscription.id, spec: { paused } } },
      {
        onSuccess: () =>
          addToast({
            title: paused ? t('Preference paused') : t('Preference resumed'),
            variant: 'success',
          }),
        onError: (mutationError) =>
          addToast({
            title: paused
              ? t('Failed to pause the preference {{name}}', {
                  name: subscription.metadata?.name,
                })
              : t('Failed to resume the preference {{name}}', {
                  name: subscription.metadata?.name,
                }),
            description: getErrorMessage(mutationError),
            variant: 'danger',
          }),
      },
    );
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <ListPagePaginatedBody
          hidePagination={isLoading || showEmptyState}
          itemCount={total}
          limit={limit}
          page={page}
          setPage={setPage}
          setLimit={setLimit}
          isLoading={isListLoading}
          error={error}
        >
          {showEmptyState ? (
            <EmptyState titleText={t('No notification preferences yet')} headingLevel="h2">
              <EmptyStateBody>
                {t('Create a preference to send matching notifications to a webhook.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Notification preferences')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Name')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th>{t('Webhook URL')}</Th>
                  <Th>{t('Filter (CEL)')}</Th>
                  <Th>{t('Last delivery')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {subscriptions.map((subscription) => {
                  const actions: Action[] = [
                    {
                      label: t('View deliveries'),
                      onClick: () => setDeliveriesFor(subscription),
                    },
                    {
                      label: t('Edit'),
                      onClick: () => setEditing(subscription),
                    },
                    {
                      label:
                        subscription.spec?.paused || subscription.status?.autoPaused
                          ? t('Resume')
                          : t('Pause'),
                      isDisabled: updateSubscription.isPending,
                      onClick: () => togglePaused(subscription),
                    },
                    {
                      label: t('Delete'),
                      isDanger: true,
                      isDisabled: deleteSubscription.isPending,
                      onClick: () => setDeleting(subscription),
                    },
                  ];
                  return (
                    <Tr key={subscription.id}>
                      <Td dataLabel={t('Name')}>{subscription.metadata?.name}</Td>
                      <Td dataLabel={t('Status')}>
                        <SubscriptionStatusLabel subscription={subscription} />
                      </Td>
                      <Td dataLabel={t('Webhook URL')}>{subscription.spec?.channel?.target}</Td>
                      <Td dataLabel={t('Filter (CEL)')}>
                        <code>{subscription.spec?.filter}</code>
                      </Td>
                      <Td dataLabel={t('Last delivery')}>
                        <LastDeliveryLabel status={subscription.status?.lastDeliveryStatus} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ActionsMenu
                          ariaLabel={t('Actions for {{name}}', {
                            name: subscription.metadata?.name,
                          })}
                          actions={actions}
                        />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPagePaginatedBody>
      </StackItem>
      {editing ? (
        <EditSubscriptionDialog subscription={editing} onClose={() => setEditing(undefined)} />
      ) : null}
      {deliveriesFor ? (
        <NotificationDeliveriesModal
          subscription={deliveriesFor}
          onClose={() => setDeliveriesFor(undefined)}
        />
      ) : null}
      {deleting ? (
        <DeleteResourceModal
          resourceName={deleting.metadata?.name}
          label={t('Webhook deliveries stop immediately. This cannot be undone.')}
          errorLabel={t('Failed to delete the preference')}
          confirmLabel={t('Delete')}
          mutation={deleteSubscription}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            addToast({ title: t('Preference deleted'), variant: 'success' });
            setDeleting(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default NotificationSubscriptionsPanel;
