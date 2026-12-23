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
import BroadcastsPanel from '@osac/ui-components/components/Notification/BroadcastsPanel';
import InboxTable from '@osac/ui-components/components/Notification/InboxTable';
import NotificationSubscriptionsPanel from '@osac/ui-components/components/Notification/NotificationSubscriptionsPanel';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type TenantNotificationsTabId = 'inbox' | 'rules' | 'broadcasts';

const RULES_TAB: TenantNotificationsTabId = 'rules';
const ANNOUNCEMENTS_TAB: TenantNotificationsTabId = 'broadcasts';

const resolveActiveTab = (
  canManageRules: boolean,
  canManageBroadcasts: boolean,
  tabParam: string | null,
): TenantNotificationsTabId => {
  if (tabParam === ANNOUNCEMENTS_TAB && canManageBroadcasts) {
    return ANNOUNCEMENTS_TAB;
  }
  if (tabParam === RULES_TAB && canManageRules) {
    return RULES_TAB;
  }
  return 'inbox';
};

const TenantNotificationsPage = () => {
  const { t } = useTranslation();
  const { allowed: rulesAllowed } = usePermissions(NotificationSubscriptions, 'list');
  const { role } = useSession();
  const [searchParams, setSearchParams] = useSearchParams();
  const canManageRules = rulesAllowed;
  const canManageBroadcasts = role === 'tenant-admin';
  const tabParam = searchParams.get('tab');
  const activeTab = resolveActiveTab(canManageRules, canManageBroadcasts, tabParam);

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
      description={
        canManageRules
          ? t('Inbox, notification preferences, and broadcasts for this tenant.')
          : t('Notifications about your workloads and platform activity.')
      }
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="tenant-notifications-tabs"
            activeKey={activeTab}
            onSelect={onSelectTab}
            aria-label={t('Tenant notifications')}
            role="region"
          >
            <Tab
              eventKey="inbox"
              tabContentId="tenant-notifications-tab-content"
              title={<TabTitleText>{t('Inbox')}</TabTitleText>}
            />
            {canManageRules ? (
              <Tab
                eventKey={RULES_TAB}
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Preferences')}</TabTitleText>}
              />
            ) : null}
            {canManageBroadcasts ? (
              <Tab
                eventKey={ANNOUNCEMENTS_TAB}
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Broadcasts')}</TabTitleText>}
              />
            ) : null}
          </Tabs>
        </StackItem>
        <StackItem>
          <TabContent
            id="tenant-notifications-tab-content"
            eventKey={activeTab}
            activeKey={activeTab}
            aria-label={t('Tenant notifications tab content')}
          >
            <TabContentBody>
              {activeTab === 'inbox' ? <InboxTable /> : null}
              {canManageRules && activeTab === RULES_TAB ? (
                <NotificationSubscriptionsPanel />
              ) : null}
              {canManageBroadcasts && activeTab === ANNOUNCEMENTS_TAB ? (
                <BroadcastsPanel scope={NotificationScope.TENANT} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantNotificationsPage;
