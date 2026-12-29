import { Navigate, useSearchParams } from 'react-router-dom';
import {
  Stack,
  StackItem,
  Tab,
  TabContent,
  TabContentBody,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { NotificationScope, NotificationSubscriptions, Notifications } from '@osac/types';
import AnnouncementsPanel from '@osac/ui-components/components/Notification/AnnouncementsPanel';
import InboxTable from '@osac/ui-components/components/Notification/inbox/InboxTable';
import NotificationSubscriptionsPanel from '@osac/ui-components/components/Notification/NotificationSubscriptionsPanel';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type TenantNotificationsTabId = 'inbox' | 'subscriptions' | 'announcements';

const SUBSCRIPTIONS_TAB: TenantNotificationsTabId = 'subscriptions';
const ANNOUNCEMENTS_TAB: TenantNotificationsTabId = 'announcements';

/** The tab param as the URL writes it; 'announcements' is the label's spelling. */
const ANNOUNCEMENTS_TAB_PARAM = 'announcements';
const LEGACY_BROADCASTS_TAB_PARAM = 'broadcasts';
const SUBSCRIPTIONS_TAB_PARAM = 'subscriptions';
const LEGACY_PREFERENCES_TAB_PARAM = 'preferences';

const isAnnouncementsTabParam = (tabParam: string | null): boolean =>
  // Both spellings deep-link to the Announcements tab: the label's, and the
  // legacy one the tab's DOM id and the URL used to write.
  tabParam === ANNOUNCEMENTS_TAB_PARAM || tabParam === LEGACY_BROADCASTS_TAB_PARAM;

const isSubscriptionsTabParam = (tabParam: string | null): boolean =>
  // Both spellings deep-link to the Subscriptions tab: the label's, and the
  // legacy one the URL used to write before the rename.
  tabParam === SUBSCRIPTIONS_TAB_PARAM || tabParam === LEGACY_PREFERENCES_TAB_PARAM;

const resolveActiveTab = (
  canManageSubscriptions: boolean,
  canManageAnnouncements: boolean,
  tabParam: string | null,
): TenantNotificationsTabId => {
  if (isAnnouncementsTabParam(tabParam) && canManageAnnouncements) {
    return ANNOUNCEMENTS_TAB;
  }
  if (isSubscriptionsTabParam(tabParam) && canManageSubscriptions) {
    return SUBSCRIPTIONS_TAB;
  }
  return 'inbox';
};

const TenantNotificationsPage = () => {
  const { t } = useTranslation();
  // The same session/role signal the shell uses to register the provider
  // console: the bell's SSAR grants the platform admin /notifications too, but
  // the tenant console is not their page — the drawer's "View all
  // notifications" and any direct link land on the provider one.
  const { role } = useSession();
  // SSAR gates each tab; the page never offers one the caller cannot open.
  const { allowed: subscriptionsAllowed } = usePermissions(NotificationSubscriptions, 'list');
  const { allowed: announcementsAllowed } = usePermissions(Notifications, 'create');
  const [searchParams, setSearchParams] = useSearchParams();

  if (role === 'admin') {
    // Preserve the query string across the redirect: an admin deep-linking
    // /notifications?tab=announcements lands on the provider Announcements
    // tab, not a silent Inbox fallback. The provider page resolves the tab
    // param itself (it has no Subscriptions tab, so that param falls back).
    const query = searchParams.toString();
    return <Navigate to={`/admin/notifications${query ? `?${query}` : ''}`} replace />;
  }

  const canManageSubscriptions = subscriptionsAllowed;
  const canManageAnnouncements = announcementsAllowed;
  const tabParam = searchParams.get('tab');
  const activeTab = resolveActiveTab(canManageSubscriptions, canManageAnnouncements, tabParam);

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

  const description =
    canManageSubscriptions && canManageAnnouncements
      ? t('Inbox, webhook subscriptions, and announcements for this tenant.')
      : canManageSubscriptions
        ? t('Inbox and webhook subscriptions for this tenant.')
        : canManageAnnouncements
          ? t('Inbox and announcements for this tenant.')
          : t('Notifications about your workloads and platform activity.');

  return (
    <ListPage title={t('Notifications')} description={description}>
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
            {canManageSubscriptions ? (
              <Tab
                eventKey={SUBSCRIPTIONS_TAB}
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Subscriptions')}</TabTitleText>}
              />
            ) : null}
            {canManageAnnouncements ? (
              <Tab
                eventKey={ANNOUNCEMENTS_TAB}
                tabContentId="tenant-notifications-tab-content"
                title={<TabTitleText>{t('Announcements')}</TabTitleText>}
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
              {canManageSubscriptions && activeTab === SUBSCRIPTIONS_TAB ? (
                <NotificationSubscriptionsPanel />
              ) : null}
              {canManageAnnouncements && activeTab === ANNOUNCEMENTS_TAB ? (
                <AnnouncementsPanel scope={NotificationScope.TENANT} />
              ) : null}
            </TabContentBody>
          </TabContent>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantNotificationsPage;
