import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Button, EmptyState, EmptyStateBody, Flex, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type Notification, NotificationScope, Notifications } from '@osac/types';
import { useDeleteResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import {
  byCreationTimestampDesc,
  masterAnnouncementsFilter,
} from '@osac/ui-components/components/Notification/notifications';
import SeverityLabel from '@osac/ui-components/components/Notification/inbox/SeverityLabel';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import SendAnnouncementDialog from './SendAnnouncementDialog';

const TITLE_COLUMN_WIDTH = 50;
const SEVERITY_COLUMN_WIDTH = 10;
const CREATED_COLUMN_WIDTH = 20;
const ACTIONS_COLUMN_WIDTH = 20;

interface AnnouncementsPanelProps {
  scope: NotificationScope;
}

/**
 * The Announcements tab: the master announcements an admin manages.
 * Deleting a master removes every per-user copy with it; per-user copies
 * never list here, so Delete always removes the audience-wide record.
 */
const AnnouncementsPanel = ({ scope }: AnnouncementsPanelProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { addToast } = useToast();
  const [sendOpen, setSendOpen] = useState(false);
  const [deleting, setDeleting] = useState<Notification>();

  // SSAR gates the delete action; the send button wires its own check.
  const { allowed: canDelete } = usePermissions(Notifications, 'delete');

  // Master announcements only: recipient empty, pinned to this panel's scope
  // so the CSP page lists platform-wide announcements and never tenant-internal
  // ones. Masters are few, so the panel lists them all and does not paginate.
  const filter = masterAnnouncementsFilter(scope);
  const { data, isLoading, error } = useListAllResources(Notifications, filter);
  const deleteNotification = useDeleteResource(Notifications);

  const announcements = [...(data?.items ?? [])].sort(byCreationTimestampDesc);
  const showEmptyState = !isLoading && !error && announcements.length === 0;

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex justifyContent={{ default: 'justifyContentFlexEnd' }}>
          <CreateButton service={Notifications} onClick={() => setSendOpen(true)}>
            {t('Send announcement')}
          </CreateButton>
        </Flex>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          {showEmptyState ? (
            <EmptyState titleText={t('No announcements yet')} headingLevel="h2">
              <EmptyStateBody>
                {scope === NotificationScope.PLATFORM
                  ? t('Publish one shared announcement for every tenant console.')
                  : t('Publish one shared announcement for this tenant console.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Announcements')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th width={TITLE_COLUMN_WIDTH}>{t('Title')}</Th>
                  <Th width={SEVERITY_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                    {t('Severity')}
                  </Th>
                  <Th width={CREATED_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                    {t('Created')}
                  </Th>
                  <Th
                    aria-label={t('Actions')}
                    width={ACTIONS_COLUMN_WIDTH}
                    className="pf-v6-u-text-align-end"
                  />
                </Tr>
              </Thead>
              <Tbody>
                {announcements.map((announcement) => {
                  const title = announcement.spec?.title ?? '';
                  const actions: Action[] = [];
                  if (canDelete) {
                    actions.push({
                      // The master's action names its blast radius — it
                      // retracts the announcement from every console — unlike
                      // a per-row Delete, which removes one row for one user.
                      label: t('Delete announcement'),
                      isDisabled: deleteNotification.isPending,
                      onClick: () => setDeleting(announcement),
                    });
                  }
                  return (
                    <Tr key={announcement.id}>
                      <Td dataLabel={t('Title')} width={TITLE_COLUMN_WIDTH}>
                        <Button
                          variant="link"
                          isInline
                          onClick={() => navigate(`/notifications/${announcement.id}`)}
                        >
                          <TruncatedText content={title} maxCharsDisplayed={80} />
                        </Button>
                      </Td>
                      <Td
                        dataLabel={t('Severity')}
                        width={SEVERITY_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        <SeverityLabel severity={announcement.spec?.severity} />
                      </Td>
                      <Td
                        dataLabel={t('Created')}
                        width={CREATED_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        <Timestamp value={announcement.metadata?.creationTimestamp} />
                      </Td>
                      <Td
                        dataLabel={t('Actions')}
                        isActionCell
                        width={ACTIONS_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        <ActionsMenu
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
      {sendOpen ? (
        <SendAnnouncementDialog scope={scope} onClose={() => setSendOpen(false)} />
      ) : null}
      {deleting ? (
        <DeleteResourceModal
          resourceName={deleting.spec?.title ?? deleting.id}
          label={t('The announcement will be removed and can no longer be seen in consoles.')}
          errorLabel={t('Failed to delete the announcement')}
          mutation={deleteNotification}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            addToast({ title: t('Announcement deleted'), variant: 'success' });
            setDeleting(undefined);
          }}
        />
      ) : null}
    </Stack>
  );
};

export default AnnouncementsPanel;
