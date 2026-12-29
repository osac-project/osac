import InboxTable from '@osac/ui-components/components/Notification/inbox/InboxTable';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const TenantNotificationsPage = () => {
  const { t } = useTranslation();

  return (
    <ListPage
      title={t('Notifications')}
      description={t('Notifications about your workloads and platform activity.')}
    >
      <InboxTable />
    </ListPage>
  );
};

export default TenantNotificationsPage;
