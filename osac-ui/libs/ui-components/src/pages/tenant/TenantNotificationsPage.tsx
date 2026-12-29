import { useState } from 'react';
import {
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { NotificationSubscriptions } from '@osac/types';
import InboxTable from '@osac/ui-components/components/Notification/InboxTable';
import NotificationSubscriptionsPanel from '@osac/ui-components/components/Notification/NotificationSubscriptionsPanel';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type TenantNotificationsTabId = 'inbox' | 'subscriptions';

const TenantNotificationsPage = () => {
  const { t } = useTranslation();
  const { allowed: subscriptionsAllowed } = usePermissions(NotificationSubscriptions, 'list');
  const [activeTab, setActiveTab] = useState<TenantNotificationsTabId>('inbox');
  const canManageSubscriptions = subscriptionsAllowed;

  return (
    <ListPage
      title={t('Notifications')}
      description={
        canManageSubscriptions
          ? t('Inbox and webhook subscriptions for this tenant.')
          : t('Notifications about your workloads and platform activity.')
      }
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="tenant-notifications-tabs"
            activeKey={activeTab}
            onSelect={(_event, eventKey) =>
              setActiveTab(String(eventKey) as TenantNotificationsTabId)
            }
            aria-label={t('Tenant notifications')}
            role="region"
          >
            <Tab
              eventKey="inbox"
              tabContentId="tenant-notifications-tab-content"
              title={<TabTitleText>{t('Inbox')}</TabTitleText>}
            />
            {canManageSubscriptions ? (
              <Tab
                eventKey="subscriptions"
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Subscriptions')}</TabTitleText>}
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
              {canManageSubscriptions && activeTab === 'subscriptions' ? (
                <NotificationSubscriptionsPanel />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantNotificationsPage;
