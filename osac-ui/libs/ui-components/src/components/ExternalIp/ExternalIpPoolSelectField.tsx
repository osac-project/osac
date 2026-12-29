import { type ExternalIPPool, ExternalIPPools } from '@osac/types';

import { useTranslation } from '../../hooks/useTranslation';
import { ResourceSelectField } from '../Form/ResourceSelectField';

interface ExternalIpPoolSelectFieldProps {
  name: string;
  fieldId: string;
}

/**
 * The tenant-facing pool picker shared by the External IP create page and the
 * inline create modal. The public pool API returns only allocatable pools, so
 * the field disables the rare zero-capacity row rather than hiding it.
 */
const ExternalIpPoolSelectField = ({ name, fieldId }: ExternalIpPoolSelectFieldProps) => {
  const { t } = useTranslation();

  return (
    <ResourceSelectField<ExternalIPPool>
      name={name}
      label={t('IP pool')}
      fieldId={fieldId}
      service={ExternalIPPools}
      isRequired
      autoSelectSingleOption
      description={t(
        'Select an assigned IP pool. The platform allocates the next available address automatically.',
      )}
      placeholder={t('Select an external IP pool')}
      loadErrorTitle={t('Error loading external IP pools')}
      emptyTitle={t('No external IP pools available')}
      emptyDescription={t('Contact your administrator to have an external IP pool provisioned.')}
      getOptionDescription={(pool) => {
        const available = pool.status?.available;
        return available === undefined
          ? undefined
          : t('{{available}} available', { available: available.toString() });
      }}
      getItemDisabledReason={(pool) =>
        pool.status?.available === 0n ? t('No available addresses in this pool') : undefined
      }
    />
  );
};

export default ExternalIpPoolSelectField;
