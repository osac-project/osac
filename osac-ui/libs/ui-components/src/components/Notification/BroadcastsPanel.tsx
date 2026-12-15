import { useEffect, useMemo, useState } from 'react';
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
import { useDeleteResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import { ANNOUNCEMENT_LIST_FILTER } from '@osac/ui-components/api/v1/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import QuotaActionsMenu, {
  type QuotaAction,
} from '@osac/ui-components/components/Quota/shared/QuotaActionsMenu';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { canDismissAnnouncement } from './NotificationDetailModal';
import SendBroadcastDialog from './SendBroadcastDialog';
import SeverityLabel from './SeverityLabel';
import { sortNewestFirst } from './sort';

const PAGE_SIZE = 10;

const BroadcastsPanel = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [sendOpen, setSendOpen] = useState(false);
  const [dismissing, setDismissing] = useState<Notification>();

  const { data, isLoading, isPlaceholderData, error } = useListAllResources(
    Notifications,
    ANNOUNCEMENT_LIST_FILTER,
  );
  const deleteNotification = useDeleteResource(Notifications);

  const broadcasts = useMemo(() => sortNewestFirst(data?.items ?? []), [data?.items]);
  const total = broadcasts.length;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);
  const pageItems = useMemo(
    () => broadcasts.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE),
    [broadcasts, currentPage],
  );

  useEffect(() => {
    if (page > lastPage) {
      setPage(lastPage);
    }
  }, [lastPage, page]);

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
                {t('Send a broadcast to alert every tenant in their console.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Broadcasts')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Severity')}</Th>
                  <Th>{t('Title')}</Th>
                  <Th>{t('Message')}</Th>
                  <Th>{t('Scope')}</Th>
                  <Th>{t('Created')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {pageItems.map((broadcast) => {
                  const title = broadcast.spec?.title ?? '';
                  const description = broadcast.spec?.description ?? '';
                  const scope = broadcast.spec?.scope;
                  const actions: QuotaAction[] = [];
                  if (canDismissAnnouncement(role, scope)) {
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
                      <Td dataLabel={t('Scope')}>
                        {broadcast.spec?.scope === NotificationScope.PLATFORM
                          ? t('Entire platform')
                          : t('Tenant')}
                      </Td>
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={broadcast.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <QuotaActionsMenu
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
        <SendBroadcastDialog onClose={() => setSendOpen(false)} onSent={() => setSendOpen(false)} />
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
