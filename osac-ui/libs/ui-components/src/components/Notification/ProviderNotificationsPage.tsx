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

import { NotificationScope, Notifications } from '@osac/types';
import AnnouncementsPanel from '@osac/ui-components/components/Notification/AnnouncementsPanel';
import InboxTable from '@osac/ui-components/components/Notification/inbox/InboxTable';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type ProviderNotificationsTabId = 'inbox' | 'announcements';

const ANNOUNCEMENTS_TAB: ProviderNotificationsTabId = 'announcements';

/** The tab param as the URL writes it; 'announcements' is the label's spelling. */
const ANNOUNCEMENTS_TAB_PARAM = 'announcements';
const LEGACY_BROADCASTS_TAB_PARAM = 'broadcasts';

const isAnnouncementsTabParam = (tabParam: string | null): boolean =>
  // Both spellings deep-link to the Announcements tab: the label's, and the
  // legacy one the tab's DOM id and the URL used to write.
  tabParam === ANNOUNCEMENTS_TAB_PARAM || tabParam === LEGACY_BROADCASTS_TAB_PARAM;

const ProviderNotificationsPage = () => {
  const { t } = useTranslation();
  const { allowed: announcementsAllowed } = usePermissions(Notifications, 'create');
  const [searchParams, setSearchParams] = useSearchParams();
  const tabParam = searchParams.get('tab');
  const activeTab: ProviderNotificationsTabId =
    isAnnouncementsTabParam(tabParam) && announcementsAllowed ? ANNOUNCEMENTS_TAB : 'inbox';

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
        announcementsAllowed
          ? t('Review platform notifications and send one-time announcements.')
          : t('Review platform notifications.')
      }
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
            {announcementsAllowed ? (
              <Tab
                eventKey={ANNOUNCEMENTS_TAB}
                tabContentId="provider-notifications-tab-content"
                title={<TabTitleText>{t('Announcements')}</TabTitleText>}
              />
            ) : null}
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
              {announcementsAllowed && activeTab === ANNOUNCEMENTS_TAB ? (
                <AnnouncementsPanel scope={NotificationScope.PLATFORM} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default ProviderNotificationsPage;
