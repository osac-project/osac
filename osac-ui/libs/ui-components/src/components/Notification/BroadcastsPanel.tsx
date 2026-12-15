import { useEffect, useState } from 'react';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  Label,
  Pagination,
  Stack,
  StackItem,
  Truncate,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import type { TFunction } from 'i18next';

import {
  type Notification,
  NotificationScope,
  NotificationSeverity,
  Notifications,
} from '@osac/types';
import { ANNOUNCEMENT_LIST_FILTER } from '@osac/ui-components/api/v1/notifications';
import {
  useDeleteResource,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import QuotaActionsMenu, {
  type QuotaAction,
} from '@osac/ui-components/components/Quota/shared/QuotaActionsMenu';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { severityPresentation } from '@osac/ui-components/components/Notification/severity';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SendBroadcastDialog from './SendBroadcastDialog';

const PAGE_SIZE = 10;

const canDismissAnnouncement = (
  role: string,
  scope: NotificationScope | undefined,
): boolean => {
  switch (scope) {
    case NotificationScope.PLATFORM:
      return role === 'admin';
    case NotificationScope.TENANT:
      return role === 'admin' || role === 'tenant-admin';
    default:
      return false;
  }
};

const severityLabel = (severity: NotificationSeverity | undefined, t: TFunction) => {
  const presentation =
    severityPresentation[severity ?? NotificationSeverity.UNSPECIFIED];
  return <Label color={presentation.color}>{t(presentation.labelKey)}</Label>;
};

const byCreationTimestampDesc = (a: Notification, b: Notification) => {
  const aSeconds = a.metadata?.creationTimestamp?.seconds ?? 0n;
  const bSeconds = b.metadata?.creationTimestamp?.seconds ?? 0n;
  if (aSeconds === bSeconds) {
    return (
      (b.metadata?.creationTimestamp?.nanos ?? 0) -
      (a.metadata?.creationTimestamp?.nanos ?? 0)
    );
  }
  return aSeconds > bSeconds ? -1 : 1;
};

const BroadcastsPanel = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const [page, setPage] = useState(1);
  const [sendOpen, setSendOpen] = useState(false);
  const [dismissing, setDismissing] = useState<Notification>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(Notifications, {
    filter: ANNOUNCEMENT_LIST_FILTER,
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const deleteNotification = useDeleteResource(Notifications);

  const broadcasts = [...(data?.items ?? [])].sort(byCreationTimestampDesc);
  const total = data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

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
                {broadcasts.map((broadcast) => {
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
                      <Td dataLabel={t('Severity')}>{severityLabel(broadcast.spec?.severity, t)}</Td>
                      <Td dataLabel={t('Title')} modifier="truncate">
                        <span title={title}>
                          <Truncate content={title} maxCharsDisplayed={48} />
                        </span>
                      </Td>
                      <Td dataLabel={t('Message')} modifier="truncate">
                        <span title={description}>
                          <Truncate content={description} maxCharsDisplayed={64} />
                        </span>
                      </Td>
                      <Td dataLabel={t('Scope')}>
                        {broadcast.metadata?.tenant === 'shared'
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
        <SendBroadcastDialog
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
