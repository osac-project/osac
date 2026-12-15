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

import InboxTable from '@osac/ui-components/components/Notification/InboxTable';
import NotificationSubscriptionsPanel from '@osac/ui-components/components/Notification/NotificationSubscriptionsPanel';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type TenantNotificationsTabId = 'inbox' | 'rules';

const TenantNotificationsPage = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const [activeTab, setActiveTab] = useState<TenantNotificationsTabId>('inbox');
  const readOnly = role === 'tenant-user';

  return (
    <ListPage
      title={t('Notifications')}
      description={
        role === 'tenant-admin'
          ? t('Inbox and webhook rules for this tenant.')
          : t(
              'Inbox and notification rules for your tenant. Rules can only be changed by a tenant administrator.',
            )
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
            <Tab
              eventKey="rules"
              tabContentId="tenant-notifications-tab-content"
              title={<TabTitleText>{t('Rules')}</TabTitleText>}
            />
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
              {activeTab === 'rules' ? (
                <NotificationSubscriptionsPanel readOnly={readOnly} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantNotificationsPage;
