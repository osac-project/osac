import { useSearchParams } from 'react-router-dom';
import {
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { NotificationScope, NotificationSubscriptions } from '@osac/types';
import AnnouncementsPanel from '@osac/ui-components/components/Notification/AnnouncementsPanel';
import InboxTable from '@osac/ui-components/components/Notification/inbox/InboxTable';
import NotificationSubscriptionsPanel from '@osac/ui-components/components/Notification/NotificationSubscriptionsPanel';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type NotificationsTabId = 'inbox' | 'subscriptions' | 'announcements';

const SUBSCRIPTIONS_TAB: NotificationsTabId = 'subscriptions';
const ANNOUNCEMENTS_TAB: NotificationsTabId = 'announcements';

const SUBSCRIPTIONS_TAB_PARAM = 'subscriptions';
const ANNOUNCEMENTS_TAB_PARAM = 'announcements';

const resolveActiveTab = (
  canManageSubscriptions: boolean,
  canManageAnnouncements: boolean,
  tabParam: string | null,
): NotificationsTabId => {
  if (tabParam === ANNOUNCEMENTS_TAB_PARAM && canManageAnnouncements) {
    return ANNOUNCEMENTS_TAB;
  }
  if (tabParam === SUBSCRIPTIONS_TAB_PARAM && canManageSubscriptions) {
    return SUBSCRIPTIONS_TAB;
  }
  return 'inbox';
};

const NotificationsPage = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  // The tab tracks the backend grant; tenant users hold no subscription verbs,
  // so the SSAR list check hides it for them.
  const { allowed: canManageSubscriptions } = usePermissions(NotificationSubscriptions, 'list');
  const canManageAnnouncements = role === 'tenant-admin' || role === 'admin';
  const announcementsScope =
    role === 'admin' ? NotificationScope.PLATFORM : NotificationScope.TENANT;
  const [searchParams, setSearchParams] = useSearchParams();
  const activeTab = resolveActiveTab(
    canManageSubscriptions,
    canManageAnnouncements,
    searchParams.get('tab'),
  );

  const onSelectTab = (_event: unknown, tabKey: string | number) => {
    const next = String(tabKey);
    setSearchParams(
      (prev) => {
        const params = new URLSearchParams(prev);
        if (next === 'inbox') {
          params.delete('tab');
        } else {
          params.set('tab', next);
        }
        return params;
      },
      { replace: true },
    );
  };

  return (
    <ListPage
      title={t('Notifications')}
      description={t('Notifications about your workloads and platform activity.')}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="notifications-tabs"
            activeKey={activeTab}
            onSelect={onSelectTab}
            aria-label={t('Notifications')}
            role="region"
          >
            <Tab
              eventKey="inbox"
              tabContentId="notifications-tab-content"
              title={<TabTitleText>{t('Inbox')}</TabTitleText>}
            />
            {canManageSubscriptions ? (
              <Tab
                eventKey={SUBSCRIPTIONS_TAB}
                tabContentId="notifications-tab-content"
                title={<TabTitleText>{t('Subscriptions')}</TabTitleText>}
              />
            ) : null}
            {canManageAnnouncements ? (
              <Tab
                eventKey={ANNOUNCEMENTS_TAB}
                tabContentId="notifications-tab-content"
                title={<TabTitleText>{t('Announcements')}</TabTitleText>}
              />
            ) : null}
          </Tabs>
        </StackItem>
        <StackItem>
          <TabContent
            id="notifications-tab-content"
            eventKey={activeTab}
            activeKey={activeTab}
            aria-label={t('Notifications tab content')}
          >
            <TabContentBody>
              {activeTab === 'inbox' ? <InboxTable /> : null}
              {canManageSubscriptions && activeTab === SUBSCRIPTIONS_TAB ? (
                <NotificationSubscriptionsPanel />
              ) : null}
              {canManageAnnouncements && activeTab === ANNOUNCEMENTS_TAB ? (
                <AnnouncementsPanel scope={announcementsScope} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default NotificationsPage;
