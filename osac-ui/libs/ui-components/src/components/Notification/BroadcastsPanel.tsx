import { useEffect, useState } from 'react';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  Pagination,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type Notification, NotificationKind, NotificationScope, Notifications } from '@osac/types';
import { useDeleteResource, useListResource } from '@osac/ui-components/api/use-resource';
import {
  ANNOUNCEMENT_LIST_FILTER,
  NEWEST_FIRST_ORDER,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { canDismissAnnouncement } from './NotificationDetailModal';
import SendBroadcastDialog from './SendBroadcastDialog';
import SeverityLabel from './SeverityLabel';

const PAGE_SIZE = 10;

interface BroadcastsPanelProps {
  scope: NotificationScope;
}

const BroadcastsPanel = ({ scope }: BroadcastsPanelProps) => {
  const { t } = useTranslation();
  const { role, tenantId } = useSession();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [sendOpen, setSendOpen] = useState(false);
  const [dismissing, setDismissing] = useState<Notification>();

  const filter =
    scope === NotificationScope.PLATFORM
      ? ANNOUNCEMENT_LIST_FILTER
      : notificationsListFilter({
          kind: NotificationKind.ANNOUNCEMENT,
          scope: NotificationScope.TENANT,
          tenant: tenantId,
        });
  const { data, isLoading, isPlaceholderData, error } = useListResource(Notifications, {
    filter,
    order: NEWEST_FIRST_ORDER,
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const deleteNotification = useDeleteResource(Notifications);

  const broadcasts = data?.items ?? [];
  const total = data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

  useEffect(() => {
    if (page > lastPage) {
      setPage(lastPage);
    }
  }, [lastPage, page]);

  const canDelete = (broadcast: Notification) => {
    const broadcastScope = broadcast.spec?.scope;
    if (scope === NotificationScope.PLATFORM) {
      return broadcastScope === NotificationScope.PLATFORM && role === 'admin';
    }
    return (
      broadcastScope === NotificationScope.TENANT && canDismissAnnouncement(role, broadcastScope)
    );
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
          <Button variant="primary" icon={<PlusIcon />} onClick={() => setSendOpen(true)}>
            {t('Send broadcast')}
          </Button>
        </Flex>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error}>
          {broadcasts.length === 0 ? (
            <EmptyState titleText={t('No broadcasts yet')} headingLevel="h2">
              <EmptyStateBody>
                {scope === NotificationScope.PLATFORM
                  ? t('Publish one shared announcement for every tenant console.')
                  : t('Publish one shared announcement for this tenant console.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Broadcasts')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Severity')}</Th>
                  <Th>{t('Title')}</Th>
                  <Th>{t('Message')}</Th>
                  <Th>{t('Tenant')}</Th>
                  <Th>{t('Created')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {broadcasts.map((broadcast) => {
                  const title = broadcast.spec?.title ?? '';
                  const description = broadcast.spec?.description ?? '';
                  const actions: ResourceAction[] = [];
                  if (canDelete(broadcast)) {
                    actions.push({
                      label: t('Dismiss'),
                      isDanger: true,
                      isDisabled: deleteNotification.isPending,
                      onClick: () => setDismissing(broadcast),
                    });
                  }
                  return (
                    <Tr key={broadcast.id}>
                      <Td dataLabel={t('Severity')}>
                        <SeverityLabel severity={broadcast.spec?.severity} />
                      </Td>
                      <Td dataLabel={t('Title')} modifier="truncate">
                        <TruncatedText content={title} maxCharsDisplayed={48} />
                      </Td>
                      <Td dataLabel={t('Message')} modifier="truncate">
                        <TruncatedText content={description} maxCharsDisplayed={64} />
                      </Td>
                      <Td dataLabel={t('Tenant')}>
                        {broadcast.spec?.scope === NotificationScope.PLATFORM
                          ? t('All tenants')
                          : (broadcast.metadata?.tenant ?? '—')}
                      </Td>
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={broadcast.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ResourceActionsMenu
                          ariaLabel={t('Actions for {{title}}', { title })}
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
      {sendOpen ? (
        <SendBroadcastDialog
          scope={scope}
          onClose={() => setSendOpen(false)}
          onSent={() => setSendOpen(false)}
        />
      ) : null}
      {dismissing ? (
        <DeleteResourceModal
          resourceName={dismissing.spec?.title ?? dismissing.id}
          label={t('The broadcast will be removed and can no longer be seen in consoles.')}
          errorLabel={t('Failed to dismiss the broadcast')}
          title={t('Dismiss broadcast?')}
          confirmLabel={t('Dismiss')}
          mutation={deleteNotification}
          variables={{ id: dismissing.id }}
          onClose={() => setDismissing(undefined)}
          onSuccess={() => {
            addToast({ title: t('Broadcast dismissed'), variant: 'success' });
            setDismissing(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default BroadcastsPanel;
