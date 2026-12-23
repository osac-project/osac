import {
  EmptyState,
  EmptyStateBody,
  Grid,
  GridItem,
  Stack,
  StackItem,
} from '@patternfly/react-core';

import { useNetworkClass } from '@osac/ui-components/api/v1/network-class';
import NetworkClassAddressPlanCard from '@osac/ui-components/components/networking/NetworkClassAddressPlanCard';
import NetworkClassOverviewCard from '@osac/ui-components/components/networking/NetworkClassOverviewCard';
import NetworkClassTenantDefaultsCard from '@osac/ui-components/components/networking/NetworkClassTenantDefaultsCard';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

export const NetworkClassPage = () => {
  const { t } = useTranslation();
  const { networkClass, isLoading, error } = useNetworkClass();

  return (
    <ListPage
      title={t('Network class')}
      description={t('How this deployment provides tenant networking. Created by the installer.')}
    >
      <ListPageBody isLoading={isLoading} error={error}>
        {!networkClass ? (
          <EmptyState titleText={t('Network class has not been created yet.')} headingLevel="h2">
            <EmptyStateBody>{t('The installer creates the network class.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Stack hasGutter>
            <StackItem>
              <NetworkClassOverviewCard networkClass={networkClass} />
            </StackItem>
            <StackItem>
              <Grid hasGutter>
                <GridItem span={12} lg={6}>
                  <NetworkClassTenantDefaultsCard defaults={networkClass.spec?.defaults} />
                </GridItem>
                <GridItem span={12} lg={6}>
                  <NetworkClassAddressPlanCard addressPlan={networkClass.spec?.addressPlan} />
                </GridItem>
              </Grid>
            </StackItem>
          </Stack>
        )}
      </ListPageBody>
    </ListPage>
  );
};

export default NetworkClassPage;
