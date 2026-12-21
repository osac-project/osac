import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  Flex,
  Label,
  Pagination,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type NotificationSubscription, NotificationSubscriptions } from '@osac/types';
import {
  useDeleteResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import EditSubscriptionDialog from './EditSubscriptionDialog';
import NotificationDeliveriesModal from './NotificationDeliveriesModal';

const PAGE_SIZE = 10;

const SubscriptionStatusLabel = ({ subscription }: { subscription: NotificationSubscription }) => {
  const { t } = useTranslation();
  if (subscription.status?.autoPaused) {
    return (
      <Label color="red" isCompact>
        {t('Auto-paused')}
      </Label>
    );
  }
  if (subscription.spec?.paused) {
    return (
      <Label color="grey" isCompact>
        {t('Paused')}
      </Label>
    );
  }
  return (
    <Label color="green" isCompact>
      {t('Active')}
    </Label>
  );
};

const LastDeliveryLabel = ({ status }: { status: string | undefined }) => {
  const { t } = useTranslation();
  if (!status) {
    return <>—</>;
  }
  const normalized = status.toLowerCase();
  if (normalized === 'failed') {
    return (
      <Label color="red" isCompact>
        {t('Failed')}
      </Label>
    );
  }
  if (normalized === 'delivered') {
    return (
      <Label color="green" isCompact>
        {t('Delivered')}
      </Label>
    );
  }
  return <>{status}</>;
};

const NotificationSubscriptionsPanel = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [editing, setEditing] = useState<NotificationSubscription>();
  const [deliveriesFor, setDeliveriesFor] = useState<NotificationSubscription>();
  const [deleting, setDeleting] = useState<NotificationSubscription>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(NotificationSubscriptions, {
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const updateSubscription = useUpdateResource(NotificationSubscriptions);
  const deleteSubscription = useDeleteResource(NotificationSubscriptions);

  const subscriptions = data?.items ?? [];
  const total = data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

  useEffect(() => {
    if (page > lastPage) {
      setPage(lastPage);
    }
  }, [lastPage, page]);

  const togglePaused = (subscription: NotificationSubscription) => {
    const isPaused = subscription.spec?.paused || subscription.status?.autoPaused;
    const paused = !isPaused;
    updateSubscription.mutate(
      { object: { id: subscription.id, spec: { paused } } },
      {
        onSuccess: () =>
          addToast({
            title: paused ? t('Notification rule paused') : t('Notification rule resumed'),
            variant: 'success',
          }),
        onError: (mutationError) =>
          addToast({
            title: paused
              ? t('Failed to pause the notification rule')
              : t('Failed to resume the notification rule'),
            description: getErrorMessage(mutationError),
            variant: 'danger',
          }),
      },
    );
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
          <Button
            variant="primary"
            icon={<PlusIcon />}
            onClick={() => navigate('/notifications/rules/create')}
          >
            {t('Create notification rule')}
          </Button>
        </Flex>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error}>
          {subscriptions.length === 0 ? (
            <EmptyState titleText={t('No notification rules yet')} headingLevel="h2">
              <EmptyStateBody>
                {t('Create a rule to send matching notifications to a webhook.')}
              </EmptyStateBody>
              <EmptyStateFooter>
                <EmptyStateActions>
                  <Button
                    variant="primary"
                    icon={<PlusIcon />}
                    onClick={() => navigate('/notifications/rules/create')}
                  >
                    {t('Create notification rule')}
                  </Button>
                </EmptyStateActions>
              </EmptyStateFooter>
            </EmptyState>
          ) : (
            <Table aria-label={t('Notification rules')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Name')}</Th>
                  <Th>{t('Status')}</Th>
                  <Th>{t('Target')}</Th>
                  <Th>{t('Match')}</Th>
                  <Th>{t('Last delivery')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {subscriptions.map((subscription) => {
                  const target = subscription.spec?.channel?.target ?? '';
                  const filter = subscription.spec?.filter ?? '';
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
                        {subscription.metadata?.name ?? t('Notification rule')}
                      </Td>
                      <Td dataLabel={t('Status')}>
                        <SubscriptionStatusLabel subscription={subscription} />
                      </Td>
                      <Td dataLabel={t('Target')} modifier="truncate">
                        <TruncatedText content={target} maxCharsDisplayed={40} />
                      </Td>
                      <Td dataLabel={t('Match')} modifier="truncate">
                        <code>
                          <TruncatedText content={filter} maxCharsDisplayed={40} />
                        </code>
                      </Td>
                      <Td dataLabel={t('Last delivery')}>
                        <LastDeliveryLabel status={subscription.status?.lastDeliveryStatus} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ResourceActionsMenu
                          ariaLabel={t('Actions for {{name}}', {
                            name: subscription.metadata?.name ?? t('Notification rule'),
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
      {total > PAGE_SIZE ? (
        <StackItem>
          <Pagination
            itemCount={total}
            perPage={PAGE_SIZE}
            page={currentPage}
            onSetPage={(_event, next) => setPage(next)}
            isCompact
          />
        </StackItem>
      ) : null}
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
          resourceName={deleting.metadata?.name ?? t('Notification rule')}
          label={t('Webhook deliveries stop immediately. This cannot be undone.')}
          errorLabel={t('Failed to delete the notification rule')}
          title={t('Delete notification rule {{name}}?', {
            name: deleting.metadata?.name ?? t('Notification rule'),
          })}
          confirmLabel={t('Delete')}
          mutation={deleteSubscription}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            addToast({ title: t('Notification rule deleted'), variant: 'success' });
            setDeleting(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default NotificationSubscriptionsPanel;
