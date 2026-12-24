import { Link } from 'react-router-dom';

import type { CatalogPricingInput, ProviderRateCardItem } from '@osac/types/private';

import { catalogItemPath, findCatalogItemId } from './catalogPricingInputLookup';
import { useTranslation } from '../../hooks/useTranslation';

interface ProviderRateCatalogMatchesProps {
  item: ProviderRateCardItem;
  catalogInputs: readonly CatalogPricingInput[];
}

const ProviderRateCatalogMatches = ({ item, catalogInputs }: ProviderRateCatalogMatchesProps) => {
  const { t } = useTranslation();

  if (item.catalogItemMatches.length === 0) {
    return <span>{t('Not in catalog')}</span>;
  }

  return (
    <ul>
      {item.catalogItemMatches.map((name, index) => {
        const id = findCatalogItemId(catalogInputs, item.service, name);
        const path = id ? catalogItemPath(item.service, id) : undefined;
        return <li key={`${name}:${index}`}>{path ? <Link to={path}>{name}</Link> : name}</li>;
      })}
    </ul>
  );
};

export default ProviderRateCatalogMatches;
