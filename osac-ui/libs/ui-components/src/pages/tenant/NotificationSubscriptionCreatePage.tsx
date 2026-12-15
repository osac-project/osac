import { useNavigate } from 'react-router-dom';
import { Breadcrumb, BreadcrumbItem, Button } from '@patternfly/react-core';

import NotificationSubscriptionWizard from '@osac/ui-components/components/Notification/NotificationSubscriptionWizard';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const NotificationSubscriptionCreatePage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();

  return (
    <ListPage
      title={t('Create notification rule')}
      description={t('Send matching notifications for this tenant to a webhook.')}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate('/notifications')}>
              {t('Notifications')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Create notification rule')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <NotificationSubscriptionWizard />
    </ListPage>
  );
};

export default NotificationSubscriptionCreatePage;
