import SingleSelectFilter from '@osac/ui-components/components/Primitives/SingleSelectFilter';

import { useTranslation } from '../../hooks/useTranslation';

interface IdentityProviderEnabledFilterProps {
  enabled?: boolean;
  onChange: (value: boolean | null) => void;
}

const IdentityProviderEnabledFilter = ({
  enabled,
  onChange,
}: IdentityProviderEnabledFilterProps) => {
  const { t } = useTranslation();

  const enabledOptions = [
    { value: 'enabled', label: t('Enabled') },
    { value: 'disabled', label: t('Disabled') },
  ];

  return (
    <SingleSelectFilter
      label={t('Enablement')}
      selected={enabled === true ? 'enabled' : enabled === false ? 'disabled' : undefined}
      options={enabledOptions}
      onSelect={(value) => {
        onChange(value === 'enabled' ? true : value === 'disabled' ? false : null);
      }}
      onClear={() => onChange(null)}
    />
  );
};

export default IdentityProviderEnabledFilter;
