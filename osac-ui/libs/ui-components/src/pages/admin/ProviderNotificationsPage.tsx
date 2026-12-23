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

import { NotificationScope } from '@osac/types';
import BroadcastsPanel from '@osac/ui-components/components/Notification/BroadcastsPanel';
import InboxTable from '@osac/ui-components/components/Notification/InboxTable';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type ProviderNotificationsTabId = 'inbox' | 'broadcasts';

const BROADCASTS_TAB: ProviderNotificationsTabId = 'broadcasts';

const ProviderNotificationsPage = () => {
  const { t } = useTranslation();
  const [searchParams, setSearchParams] = useSearchParams();
  const tabParam = searchParams.get('tab');
  const activeTab: ProviderNotificationsTabId =
    tabParam === BROADCASTS_TAB ? BROADCASTS_TAB : 'inbox';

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
      description={t('Review platform notifications and send one-time broadcasts.')}
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            id="provider-notifications-tabs"
            activeKey={activeTab}
            onSelect={onSelectTab}
            aria-label={t('Provider notifications')}
            role="region"
          >
            <Tab
              eventKey="inbox"
              tabContentId="provider-notifications-tab-content"
              title={<TabTitleText>{t('Inbox')}</TabTitleText>}
            />
            <Tab
              eventKey="broadcasts"
              tabContentId="provider-notifications-tab-content"
              title={<TabTitleText>{t('Broadcasts')}</TabTitleText>}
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
              {activeTab === 'broadcasts' ? (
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
