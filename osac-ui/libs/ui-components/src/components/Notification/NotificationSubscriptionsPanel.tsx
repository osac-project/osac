import { useState } from 'react';
import {
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  ExpandableSection,
  Flex,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type NotificationSubscription, NotificationSubscriptions } from '@osac/types';
import {
  useDeleteResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import {
  ResourceStatusLabel,
  type StatusKind,
} from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { subscriptionSummary, subscriptionValuesFromFilter } from './CreateWizard/utils';
import EditSubscriptionDialog from './EditSubscriptionDialog';
import NotificationDeliveriesModal from './NotificationDeliveriesModal';

const PAGE_SIZE = 10;

const SubscriptionStatusLabel = ({ subscription }: { subscription: NotificationSubscription }) => {
  const { t } = useTranslation();
  const status: StatusKind = subscription.status?.autoPaused
    ? 'failed'
    : subscription.spec?.paused
      ? 'unspecified'
      : 'ready';
  const text = subscription.status?.autoPaused
    ? t('Auto-paused')
    : subscription.spec?.paused
      ? t('Paused')
      : t('Active');
  return <ResourceStatusLabel status={status} text={text} isCompact />;
};

const LastDeliveryLabel = ({ status }: { status: string | undefined }) => {
  const { t } = useTranslation();
  if (!status) {
    return <>—</>;
  }
  const normalized = status.toLowerCase();
  const kind: StatusKind =
    normalized === 'failed' ? 'failed' : normalized === 'delivered' ? 'ready' : 'unspecified';
  const text =
    normalized === 'failed'
      ? t('Failed')
      : normalized === 'delivered'
        ? t('Delivered')
        : t('Unspecified');
  return <ResourceStatusLabel status={kind} text={text} isCompact />;
};

/** Human-readable match summary with the raw CEL demoted to an expandable. */
const SubscriptionMatchCell = ({ subscription }: { subscription: NotificationSubscription }) => {
  const { t } = useTranslation();
  const filter = subscription.spec?.filter ?? '';
  return (
    <Stack>
      <span>{subscriptionSummary(subscriptionValuesFromFilter(filter), t)}</span>
      <ExpandableSection toggleText={t('Show the filter (CEL)')}>
        <code>{filter}</code>
      </ExpandableSection>
    </Stack>
  );
};

const NotificationSubscriptionsPanel = () => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const [editing, setEditing] = useState<NotificationSubscription>();
  const [deliveriesFor, setDeliveriesFor] = useState<NotificationSubscription>();
  const [deleting, setDeleting] = useState<NotificationSubscription>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(NotificationSubscriptions, {
    limit: PAGE_SIZE,
  });
  const updateSubscription = useUpdateResource(NotificationSubscriptions);
  const deleteSubscription = useDeleteResource(NotificationSubscriptions);

  const subscriptions = data?.items ?? [];

  const togglePaused = (subscription: NotificationSubscription) => {
    const isPaused = subscription.spec?.paused || subscription.status?.autoPaused;
    const paused = !isPaused;
    updateSubscription.mutate(
      { object: { id: subscription.id, spec: { paused } } },
      {
        onSuccess: () =>
          addToast({
            title: paused
              ? t('Notification preference paused')
              : t('Notification preference resumed'),
            variant: 'success',
          }),
        onError: (mutationError) =>
          addToast({
            title: t('Failed to save {{name}}', {
              name: subscription.metadata?.name ?? t('Notification preference'),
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
            <CreateButton service={NotificationSubscriptions} to="/notifications/rules/create">
              {t('Add preference')}
            </CreateButton>
          </Flex>
        </StackItem>
      ) : null}
      <StackItem>
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error}>
          {subscriptions.length === 0 ? (
            <EmptyState titleText={t('No preferences yet')} headingLevel="h2">
              <EmptyStateBody>
                {t('Save a preference to send matching notifications to a webhook.')}
              </EmptyStateBody>
              <EmptyStateFooter>
                <EmptyStateActions>
                  <CreateButton
                    service={NotificationSubscriptions}
                    to="/notifications/rules/create"
                  >
                    {t('Add preference')}
                  </CreateButton>
                </EmptyStateActions>
              </EmptyStateFooter>
            </EmptyState>
          ) : (
            <Table aria-label={t('Notification preferences')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Name')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th>{t('Webhook URL')}</Th>
                  <Th>{t('Match')}</Th>
                  <Th>{t('Last delivery')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {subscriptions.map((subscription) => {
                  const target = subscription.spec?.channel?.target ?? '';
                  const actions: ResourceAction[] = [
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
                      <Td dataLabel={t('Name')}>
                        {subscription.metadata?.name ?? t('Notification preference')}
                      </Td>
                      <Td dataLabel={t('Status')}>
                        <SubscriptionStatusLabel subscription={subscription} />
                      </Td>
                      <Td dataLabel={t('Webhook URL')}>{target}</Td>
                      <Td dataLabel={t('Match')}>
                        <SubscriptionMatchCell subscription={subscription} />
                      </Td>
                      <Td dataLabel={t('Last delivery')}>
                        <LastDeliveryLabel status={subscription.status?.lastDeliveryStatus} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ResourceActionsMenu
                          ariaLabel={t('Actions for {{name}}', {
                            name: subscription.metadata?.name ?? t('Notification preference'),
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
          resourceName={deleting.metadata?.name ?? t('Notification preference')}
          label={t('Webhook deliveries stop immediately. This cannot be undone.')}
          errorLabel={t('Failed to delete the notification preference')}
          confirmLabel={t('Delete')}
          mutation={deleteSubscription}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            addToast({ title: t('Notification preference deleted'), variant: 'success' });
            setDeleting(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default NotificationSubscriptionsPanel;
