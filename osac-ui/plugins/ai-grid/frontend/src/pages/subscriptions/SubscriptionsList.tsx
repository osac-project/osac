// Ported from krisv/ai-grid-cloud-provider-poc src/app/pages/maas-governance/SubscriptionsTab.tsx at 62319b8.
// Adapted from opendatahub-io/odh-dashboard
// packages/maas/frontend/src/app/pages/maas-governance/SubscriptionsTab.tsx
// upstream commit: 8051fbbea117457b4da4074fb2856b732e6677a4
// Telemetry is dropped. The page and its states are the console's (PageStateSection), and a delete
// says so in a toast, as every list does. It reads Subscriptions/List, Models/List and Tenants/List
// over Connect (useSubscriptions).
import { useOrganizationDirectory } from '../organizations/tenantDirectory';
import { useCallback, useMemo, useState } from 'react';
import { Alert, AlertActionLink, Button, Stack, StackItem } from '@patternfly/react-core';
import { createPath, Link, useLocation } from 'react-router-dom';
import { EmptyListState } from '../../components/states/EmptyListState';
import { PageStateSection } from '../../components/states/PageStateSection';
import { useConsoleSession } from '../../context/useConsoleSession';
import type { Subscription } from '../../gen/ai_grid/v1/subscription_type_pb';
import { getSubscriptionCreateUrl } from '../../utilities/maasGovernanceNavigation';
import { useCatalogPages } from '../catalogPages';
import type { SubscriptionsFilterDataType } from './allSubscriptions/const';
import { initialSubscriptionsFilterData, SubscriptionsFilterOptions } from './allSubscriptions/const';
import type { ModelsState } from './allSubscriptions/ExpandedModelsPanel';
import { SubscriptionsTable } from './allSubscriptions/SubscriptionsTable';
import { SubscriptionsToolbar } from './allSubscriptions/SubscriptionsToolbar';
import { useDeleteSubscription } from './hooks/useDeleteSubscription';
import {
  descriptionOf,
  groupsOf,
  modelForRef,
  modelIdsOf,
  modelRefsOf,
  organizationRefForTenant,
  organizationRefOf,
} from './subscriptionText';
import { displayNameOf } from '../models/modelView';
import {
  useSharedCatalogSource,
  useSubscriptionReadTransport,
  useSubscriptionWriteTransport,
} from './subscriptionReadTransport';
import { useModelsByIds, useSubscriptionList } from './useSubscriptions';

export const SubscriptionsList: React.FC = () => {
  const { data: subscriptions, loaded, error, isFetching, refresh: refreshSubscriptions } = useSubscriptionList();
  // Only the models the listed subscriptions name (Models/List filtered by their ids), not the fleet.
  const sharedCatalog = useSharedCatalogSource();
  const modelIds = useMemo(() => (sharedCatalog ? modelIdsOf(subscriptions) : []), [sharedCatalog, subscriptions]);
  const { data: models, loaded: modelsLoaded, error: modelsError, refresh: refreshModels } = useModelsByIds(modelIds);
  const { data: organizations, known: organizationsKnown } = useOrganizationDirectory();
  const { user } = useConsoleSession();
  const state = { returnTo: createPath(useLocation()) };
  const { subscriptionsPath, showSkeleton = false } = useCatalogPages();
  const fulfillment = !!useSubscriptionReadTransport();
  const writeTransport = useSubscriptionWriteTransport();
  const canWrite = !!user?.isProviderAdmin && sharedCatalog && (!fulfillment || !!writeTransport);
  const refresh = useCallback(() => {
    void refreshSubscriptions();
    void refreshModels();
  }, [refreshSubscriptions, refreshModels]);
  const [filterData, setFilterData] = useState<SubscriptionsFilterDataType>(initialSubscriptionsFilterData);
  const [confirmDelete, deleteDialog] = useDeleteSubscription({
    // The list refetches once the delete lands; the notification center says how it went.
    onDeleted: () => undefined,
  });

  const onFilterUpdate = useCallback(
    (key: SubscriptionsFilterOptions, value?: string) => setFilterData((prev) => ({ ...prev, [key]: value })),
    [],
  );
  const onClearFilters = useCallback(() => setFilterData(initialSubscriptionsFilterData), []);

  const organizationOf = useCallback(
    (s: Subscription) =>
      fulfillment
        ? organizationRefForTenant(s, organizations)
        : organizationRefOf(s, organizations, organizationsKnown),
    [fulfillment, organizations, organizationsKnown],
  );

  // The models fill in the models' clusters and let the model filter match their display name and
  // description. When their last load failed, only what the subscriptions say is known.
  let modelsState: ModelsState = 'loading';
  if (modelsLoaded) {
    modelsState = modelsError ? 'failed' : 'loaded';
  }

  const filteredSubscriptions = useMemo(() => {
    const keyword = filterData[SubscriptionsFilterOptions.keyword]?.trim().toLowerCase();
    const model = filterData[SubscriptionsFilterOptions.model]?.trim().toLowerCase();
    const group = filterData[SubscriptionsFilterOptions.group]?.trim().toLowerCase();
    const matches = (term: string, ...values: (string | undefined)[]) =>
      values.some((value) => value?.toLowerCase().includes(term));
    return subscriptions.filter(
      (sub) =>
        (!keyword || matches(keyword, sub.id, displayNameOf(sub), descriptionOf(sub))) &&
        // A model matches by its name (ID), display name or description, from the reference or the
        // model it names.
        (!model ||
          modelRefsOf(sub).some((ref) => {
            const named = modelForRef(models, ref);
            return matches(model, ref.name, ref.displayName, ref.description, named?.displayName, named?.description);
          })) &&
        (!group || groupsOf(sub).some((g) => matches(group, g))),
    );
  }, [subscriptions, models, filterData]);

  const body = () => {
    if (loaded && subscriptions.length === 0) {
      return (
        <EmptyListState
          title="No subscriptions"
          data-testid="empty-subscriptions-page"
          action={
            canWrite && (
              <Button
                variant="primary"
                component={(props) => (
                  <Link {...props} to={getSubscriptionCreateUrl(subscriptionsPath)} state={state} />
                )}
                data-testid="create-subscription-button"
              >
                Create subscription
              </Button>
            )
          }
        >
          To grant organizations access to models in the AI grid, create a subscription.
        </EmptyListState>
      );
    }
    return (
      <Stack hasGutter>
        {loaded && modelsState === 'failed' && (
          <StackItem>
            <Alert
              isInline
              variant="warning"
              title="Unable to load models"
              actionLinks={<AlertActionLink onClick={refresh}>Retry</AlertActionLink>}
              data-testid="subscriptions-models-unavailable"
            >
              The clusters each model is deployed to are not shown, and the model filter matches only the model names
              and descriptions saved in each subscription.
            </Alert>
          </StackItem>
        )}
        <StackItem>
          <SubscriptionsTable
            subscriptions={filteredSubscriptions}
            isLoading={!loaded}
            organizationOf={organizationOf}
            models={models}
            modelsState={modelsState}
            onClearFilters={onClearFilters}
            toolbarContent={
              <SubscriptionsToolbar
                filterData={filterData}
                onFilterUpdate={onFilterUpdate}
                canWrite={canWrite}
                onRefresh={refresh}
                isLoading={!loaded}
                isRefreshing={showSkeleton && loaded && isFetching}
              />
            }
            canWrite={canWrite}
            onDelete={confirmDelete}
          />
        </StackItem>
      </Stack>
    );
  };

  return (
    <>
      <PageStateSection
        title="Subscriptions"
        description="Manage subscriptions for user groups. Subscriptions control which models their members can access, and enforce token limits for each one."
        loaded={loaded}
        error={error}
        onRetry={refresh}
        subject="Subscriptions"
        loadingLabel="Loading subscriptions"
        showWhileLoading={showSkeleton}
      >
        {body()}
      </PageStateSection>
      {deleteDialog}
    </>
  );
};
