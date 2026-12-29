import { List, ListItem, Spinner } from '@patternfly/react-core';
import { Link } from 'react-router-dom';
import { DetailsSection } from '../../components/DetailsSection';
import { LoadFailedAlert } from '../../components/states/LoadFailedAlert';
import { SectionEmptyState } from '../../components/states/SectionEmptyState';
import { getSubscriptionViewUrl } from '../../utilities/maasGovernanceNavigation';
import { useCatalogPages } from '../catalogPages';
import { displayNameOf } from './modelView';
import { useSubscriptionsUsingModel } from './useModels';
import { useSharedCatalogSource } from '../subscriptions/subscriptionReadTransport';

export const ModelSubscriptionLinks = ({ modelId }: { modelId: string }) => {
  const { subscriptionsPath } = useCatalogPages();
  const { data, loaded, error, refresh } = useSubscriptionsUsingModel(modelId);

  const sharedCatalog = useSharedCatalogSource();

  return (
    <DetailsSection title="Subscriptions">
      {!sharedCatalog ? (
        <SectionEmptyState title="Models and subscriptions use different sources" />
      ) : !loaded ? (
        <Spinner size="sm" aria-label="Loading subscriptions" />
      ) : error ? (
        <LoadFailedAlert object="subscriptions" error={error} onRetry={() => void refresh()} isCompact />
      ) : data.length ? (
        <List>
          {data.map((subscription) => (
            <ListItem key={subscription.id}>
              <Link to={getSubscriptionViewUrl(subscription.id, subscriptionsPath)}>{displayNameOf(subscription)}</Link>
            </ListItem>
          ))}
        </List>
      ) : (
        <SectionEmptyState title="No subscriptions" />
      )}
    </DetailsSection>
  );
};
