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

import { type Notification, NotificationScope, Notifications } from '@osac/types';
import { useDeleteResource, useListResource } from '@osac/ui-components/api/use-resource';
import {
  NEWEST_FIRST_ORDER,
  canDismissAnnouncement,
  masterAnnouncementsFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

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

  // The Broadcasts tab manages master announcements only: recipient empty.
  // Per-user copies never appear here, so Dismiss always deletes the
  // audience-wide record the backend cascades on.
  const filter = masterAnnouncementsFilter(
    scope === NotificationScope.PLATFORM ? undefined : NotificationScope.TENANT,
  );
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
    if (!canDismissAnnouncement(role, broadcast.spec?.scope)) {
      return false;
    }
    if (broadcast.spec?.scope === NotificationScope.TENANT) {
      // The list only shows rows for tenants the caller may see, but the
      // delete action must not trust that: check the row's tenant explicitly.
      return broadcast.metadata?.tenant === tenantId;
    }
    return true;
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
                  {scope === NotificationScope.PLATFORM ? <Th>{t('Tenant')}</Th> : null}
                  <Th>{t('Created')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {broadcasts.map((broadcast) => {
                  const title = broadcast.spec?.title ?? '';
                  const description = broadcast.spec?.description ?? '';
                  // The scope cell is dropped: a blank tenant column reads as
                  // "platform-wide", which the CSP broadcast list makes obvious.
                  const tenantLabel =
                    broadcast.spec?.scope === NotificationScope.TENANT
                      ? (broadcast.metadata?.tenant ?? '—')
                      : undefined;
                  const actions: ResourceAction[] = [];
                  if (canDelete(broadcast)) {
                    actions.push({
                      label: t('Dismiss'),
                      isDisabled: deleteNotification.isPending,
                      onClick: () => setDismissing(broadcast),
                    });
                  }
                  return (
                    <Tr key={broadcast.id}>
                      <Td dataLabel={t('Severity')}>
                        <SeverityLabel severity={broadcast.spec?.severity} />
                      </Td>
                      <Td dataLabel={t('Title')}>{title}</Td>
                      <Td dataLabel={t('Message')}>{description}</Td>
                      {scope === NotificationScope.PLATFORM ? (
                        <Td dataLabel={t('Tenant')}>{tenantLabel}</Td>
                      ) : null}
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={broadcast.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ResourceActionsMenu
                          ariaLabel={t('Actions for {{name}}', { name: title })}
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
      {sendOpen ? <SendBroadcastDialog scope={scope} onClose={() => setSendOpen(false)} /> : null}
      {dismissing ? (
        <DeleteResourceModal
          resourceName={dismissing.spec?.title ?? dismissing.id}
          label={t('The broadcast will be removed and can no longer be seen in consoles.')}
          errorLabel={t('Failed to dismiss the broadcast')}
          title={t('Dismiss broadcast?')}
          confirmLabel={t('Dismiss')}
          confirmVariant="primary"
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
