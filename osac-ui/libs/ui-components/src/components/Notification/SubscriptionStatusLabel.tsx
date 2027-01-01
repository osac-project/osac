import type { NotificationSubscription } from '@osac/types';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const SubscriptionStatusLabel = ({ subscription }: { subscription: NotificationSubscription }) => {
  const { t } = useTranslation();
  if (subscription.status?.autoPaused) {
    return <ResourceStatusLabel status="failed" text={t('Auto-paused')} isCompact />;
  }
  if (subscription.spec?.paused) {
    return <ResourceStatusLabel status="unspecified" text={t('Paused')} isCompact />;
  }
  return <ResourceStatusLabel status="ready" text={t('Active')} isCompact />;
};

export default SubscriptionStatusLabel;
