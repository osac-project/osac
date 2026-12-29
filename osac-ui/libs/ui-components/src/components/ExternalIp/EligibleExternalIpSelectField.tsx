import { type ExternalIP, ExternalIPs } from '@osac/types';

import type { CelFilter } from '../../api/cel';
import { useTranslation } from '../../hooks/useTranslation';
import { ResourceSelectField } from '../Form/ResourceSelectField';

/** `IP name · address`, the format the NAT gateway picker offers. */
export const externalIpOptionLabel = (externalIp: ExternalIP): string => {
  const name = externalIp.metadata?.name || externalIp.id;
  return `${name} · ${externalIp.status?.address || '—'}`;
};

export interface EligibleExternalIpSelectFieldProps {
  name: string;
  fieldId: string;
  /**
   * Server-side candidate filter, usually `unallocatedExternalIpFilter(project)`.
   * Undefined disables the query.
   */
  candidateFilter: CelFilter<ExternalIP> | undefined;
  isRequired?: boolean;
  /** Disables the whole control, e.g. until the network is selected. */
  isDisabled?: boolean;
  emptyTitle?: string;
  emptyDescription?: string;
  createOption?: { label: string; onSelect: () => void };
  /** Item for a pending selection that is not part of the fetched list. */
  selectedItem?: ExternalIP;
  formatOptionLabel?: (externalIp: ExternalIP) => string;
  autoSelectSingleOption?: boolean;
  onSelectResource?: (
    value: { id: string; name: string },
    externalIp?: ExternalIP,
  ) => void | Promise<void>;
}

/**
 * The shared external-IP picker: candidates come from the server-side filter
 * alone (main's rule: Allocated and attached == false), with no client-side
 * consumer check.
 */
const EligibleExternalIpSelectField = ({
  name,
  fieldId,
  candidateFilter,
  isRequired = false,
  isDisabled = false,
  emptyTitle,
  emptyDescription,
  createOption,
  selectedItem,
  formatOptionLabel,
  autoSelectSingleOption = false,
  onSelectResource,
}: EligibleExternalIpSelectFieldProps) => {
  const { t } = useTranslation();

  return (
    <ResourceSelectField<ExternalIP>
      name={name}
      label={t('External IP')}
      fieldId={fieldId}
      service={ExternalIPs}
      request={{ filter: candidateFilter }}
      isQueryEnabled={candidateFilter !== undefined}
      isRequired={isRequired}
      isDisabled={isDisabled}
      autoSelectSingleOption={autoSelectSingleOption}
      placeholder={t('Select an external IP')}
      loadErrorTitle={t('Error loading external IPs')}
      emptyTitle={emptyTitle}
      emptyDescription={emptyDescription}
      createOption={createOption}
      selectedItem={selectedItem}
      formatOptionLabel={formatOptionLabel}
      onSelectResource={onSelectResource}
    />
  );
};

export default EligibleExternalIpSelectField;
