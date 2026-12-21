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

import { NotificationScope } from '@osac/types';
import BroadcastsPanel from '@osac/ui-components/components/Notification/BroadcastsPanel';
import InboxTable from '@osac/ui-components/components/Notification/InboxTable';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type ProviderNotificationsTabId = 'inbox' | 'announcements';

const ProviderNotificationsPage = () => {
  const { t } = useTranslation();
  const [activeTab, setActiveTab] = useState<ProviderNotificationsTabId>('inbox');

  return (
    <ListPage
      title={t('Notifications')}
      description={t('Review platform notifications and send announcements.')}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="provider-notifications-tabs"
            activeKey={activeTab}
            onSelect={(_event, eventKey) =>
              setActiveTab(String(eventKey) as ProviderNotificationsTabId)
            }
            aria-label={t('Provider notifications')}
            role="region"
          >
            <Tab
              eventKey="inbox"
              tabContentId="provider-notifications-tab-content"
              title={<TabTitleText>{t('Inbox')}</TabTitleText>}
            />
            <Tab
              eventKey="announcements"
              tabContentId="provider-notifications-tab-content"
              title={<TabTitleText>{t('Announcements')}</TabTitleText>}
            />
          </Tabs>
        </StackItem>
        <StackItem>
          <TabContent
            id="provider-notifications-tab-content"
            eventKey={activeTab}
            activeKey={activeTab}
            aria-label={t('Provider notifications tab content')}
          >
            <TabContentBody>
              {activeTab === 'inbox' ? <InboxTable /> : null}
              {activeTab === 'announcements' ? (
                <BroadcastsPanel scope={NotificationScope.PLATFORM} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default ProviderNotificationsPage;
