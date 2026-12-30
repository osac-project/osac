import { useState } from 'react';
import {
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  Flex,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type NotificationSubscription, NotificationSubscriptions } from '@osac/types';
import {
  useDeleteResource,
  useListAllResources,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import EditSubscriptionDialog from './EditSubscriptionDialog';
import NotificationDeliveriesModal from './NotificationDeliveriesModal';

/** Route of the subscriptions wizard; the CreateButton links to it. */
const SUBSCRIPTIONS_CREATE_PATH = '/notifications/subscriptions/create';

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
  // SSAR gates the mutating row actions; the create button wires its own check.
  const { allowed: canUpdate } = usePermissions(NotificationSubscriptions, 'update');
  const { allowed: canDelete } = usePermissions(NotificationSubscriptions, 'delete');
  const [editing, setEditing] = useState<NotificationSubscription>();
  const [deliveriesFor, setDeliveriesFor] = useState<NotificationSubscription>();
  const [deleting, setDeleting] = useState<NotificationSubscription>();

  const { data, isLoading, error } = useListAllResources(NotificationSubscriptions);
  const updateSubscription = useUpdateResource(NotificationSubscriptions);
  const deleteSubscription = useDeleteResource(NotificationSubscriptions);

  const subscriptions = data?.items ?? [];
  const showEmptyState = !isLoading && !error && subscriptions.length === 0;

  const togglePaused = (subscription: NotificationSubscription) => {
    const isPaused = subscription.spec?.paused || subscription.status?.autoPaused;
    const paused = !isPaused;
    updateSubscription.mutate(
      { object: { id: subscription.id, spec: { paused } } },
      {
        onSuccess: () =>
          addToast({
            title: paused ? t('Subscription paused') : t('Subscription resumed'),
            variant: 'success',
          }),
        onError: (mutationError) =>
          addToast({
            title: paused
              ? t('Failed to pause the subscription {{name}}', {
                  name: subscription.metadata?.name,
                })
              : t('Failed to resume the subscription {{name}}', {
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
      {subscriptions.length > 0 ? (
        <StackItem>
          <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
            <CreateButton service={NotificationSubscriptions} to={SUBSCRIPTIONS_CREATE_PATH}>
              {t('Add subscription')}
            </CreateButton>
          </Flex>
        </StackItem>
      ) : null}
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          {showEmptyState ? (
            <EmptyState titleText={t('No notification subscriptions yet')} headingLevel="h2">
              <EmptyStateBody>
                {t('Create a subscription to send matching notifications to a webhook.')}
              </EmptyStateBody>
              <EmptyStateFooter>
                <EmptyStateActions>
                  <CreateButton service={NotificationSubscriptions} to={SUBSCRIPTIONS_CREATE_PATH}>
                    {t('Add subscription')}
                  </CreateButton>
                </EmptyStateActions>
              </EmptyStateFooter>
            </EmptyState>
          ) : (
            <Table aria-label={t('Notification subscriptions')} variant="compact" borders>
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
                  ];
                  if (canUpdate) {
                    actions.push({
                      label: t('Edit'),
                      onClick: () => setEditing(subscription),
                    });
                    actions.push({
                      label:
                        subscription.spec?.paused || subscription.status?.autoPaused
                          ? t('Resume')
                          : t('Pause'),
                      isDisabled: updateSubscription.isPending,
                      onClick: () => togglePaused(subscription),
                    });
                  }
                  if (canDelete) {
                    actions.push({
                      label: t('Delete'),
                      isDanger: true,
                      isDisabled: deleteSubscription.isPending,
                      onClick: () => setDeleting(subscription),
                    });
                  }
                  return (
                    <Tr key={subscription.id}>
                      <Td dataLabel={t('Name')}>{subscription.metadata?.name}</Td>
                      <Td dataLabel={t('Status')}>
                        <SubscriptionStatusLabel subscription={subscription} />
                      </Td>
                      <Td dataLabel={t('Webhook URL')}>
                        <TruncatedText
                          content={subscription.spec?.channel?.target}
                          maxCharsDisplayed={64}
                        />
                      </Td>
                      <Td dataLabel={t('Filter (CEL)')}>
                        <code>
                          <TruncatedText
                            content={subscription.spec?.filter}
                            maxCharsDisplayed={64}
                          />
                        </code>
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
        </ListPageBody>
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
          errorLabel={t('Failed to delete the subscription')}
          mutation={deleteSubscription}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            addToast({ title: t('Subscription deleted'), variant: 'success' });
            setDeleting(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default NotificationSubscriptionsPanel;
