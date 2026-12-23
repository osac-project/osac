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

type TenantNotificationsTabId = 'inbox' | 'rules';

const TenantNotificationsPage = () => {
  const { t } = useTranslation();
  const { allowed: rulesAllowed } = usePermissions(NotificationSubscriptions, 'list');
  const [activeTab, setActiveTab] = useState<TenantNotificationsTabId>('inbox');
  const canManageRules = rulesAllowed;

  return (
    <ListPage
      title={t('Notifications')}
      description={
        canManageRules
          ? t('Inbox and webhook rules for this tenant.')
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
            {canManageRules ? (
              <Tab
                eventKey="rules"
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Rules')}</TabTitleText>}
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
              {canManageRules && activeTab === 'rules' ? <NotificationSubscriptionsPanel /> : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantNotificationsPage;
