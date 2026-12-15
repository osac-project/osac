import SingleSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/SingleSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { type CatalogPublishedFilter } from './catalogItemDisplay';

interface CatalogPublishedStatusFilterProps {
  selected?: CatalogPublishedFilter;
  onChange: (publishedState: CatalogPublishedFilter) => void;
  onClear: () => void;
}

const CatalogPublishedStatusFilter = ({
  selected,
  onChange,
  onClear,
}: CatalogPublishedStatusFilterProps) => {
  const { t } = useTranslation();

  const publishedStatusOptions: FilterOption<CatalogPublishedFilter>[] = [
    { value: 'published', label: t('Published') },
    { value: 'unpublished', label: t('Unpublished') },
  ];

  return (
    <SingleSelectFilter
      label={t('Publication status')}
      options={publishedStatusOptions}
      selected={selected}
      onSelect={onChange}
      onClear={onClear}
    />
  );
};

export default CatalogPublishedStatusFilter;
