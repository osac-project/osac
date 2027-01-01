import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const LastDeliveryLabel = ({ status }: { status: string | undefined }) => {
  const { t } = useTranslation();
  if (!status) {
    return <>—</>;
  }
  const normalized = status.toLowerCase();
  if (normalized === 'failed') {
    return <ResourceStatusLabel status="failed" text={t('Failed')} isCompact />;
  }
  if (normalized === 'delivered') {
    return <ResourceStatusLabel status="ready" text={t('Delivered')} isCompact />;
  }
  return <ResourceStatusLabel status="unspecified" text={t('Unspecified')} isCompact />;
};

export default LastDeliveryLabel;
