import { useMemo, useState } from 'react';
import {
  Badge,
  Button,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { QuotaLimitRequestState } from '@osac/types';
import {
  useEnabledQuotaServices,
  useQuotaDimensions,
  useQuotaLimitRequests,
  useQuotaUsage,
} from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import {
  describeQuotaDimensions,
  isQuotaDimensionEnabled,
} from '@osac/ui-components/components/Quota/quotaDimensions';
import QuotaProjectsTable from '@osac/ui-components/components/Quota/QuotaProjectsTable';
import QuotaRequestDialog from '@osac/ui-components/components/Quota/QuotaRequestDialog';
import QuotaRequestsTable from '@osac/ui-components/components/Quota/QuotaRequestsTable';
import QuotaThresholdsTable from '@osac/ui-components/components/Quota/QuotaThresholdsTable';
import QuotaUsageTable from '@osac/ui-components/components/Quota/QuotaUsageTable';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

type QuotasTabId = 'ceiling' | 'projects' | 'thresholds' | 'requests';

const TenantQuotasPage = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const enabledServices = useEnabledQuotaServices();
  const dimensions = useQuotaDimensions();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('ceiling');
  const [requestOpen, setRequestOpen] = useState(false);
  const { data: usage, isLoading, error } = useQuotaUsage(tenantId);
  const { data: requests } = useQuotaLimitRequests(tenantId);

  const pendingRequests =
    requests?.items.filter((request) => request.status?.state === QuotaLimitRequestState.PENDING) ??
    [];

  const projects = useMemo(
    () => (usage?.projects ?? []).filter((project) => project.project !== ''),
    [usage?.projects],
  );

  const dimensionSuggestions = useMemo(
    () =>
      describeQuotaDimensions([
        ...(usage?.dimensions ?? []).map((dimension) => dimension.dimension),
        ...projects.flatMap((project) =>
          project.dimensions.map((dimension) => dimension.dimension),
        ),
        ...dimensions.map((dimension) => dimension.id),
      ])
        .filter((dimension) => isQuotaDimensionEnabled(dimension.id, enabledServices))
        .map((dimension) => dimension.id),
    [dimensions, enabledServices, projects, usage?.dimensions],
  );

  return (
    <ListPage
      title={t('Quotas')}
      description={t('Tenant ceiling, project distribution, and increase requests.')}
      actions={
        <Button variant="secondary" onClick={() => setRequestOpen(true)}>
          {t('Request quota increase')}
        </Button>
      }
    >
      <Stack hasGutter>
        <StackItem>
          <Tabs
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Tenant quota management')}
          >
            <Tab eventKey="ceiling" title={<TabTitleText>{t('Ceiling')}</TabTitleText>}>
              <ListPageBody isLoading={isLoading} error={error}>
                <QuotaUsageTable
                  dimensions={usage?.dimensions ?? []}
                  ariaLabel={t('Tenant quota ceiling')}
                  emptyMessage={t('No quota dimensions are configured for this tenant.')}
                />
              </ListPageBody>
            </Tab>
            <Tab eventKey="projects" title={<TabTitleText>{t('Projects')}</TabTitleText>}>
              <ListPageBody isLoading={isLoading} error={error}>
                {projects.length === 0 ? (
                  <EmptyState titleText={t('No projects found')} headingLevel="h2">
                    <EmptyStateBody>
                      {t('Create a project before dividing the tenant ceiling between projects.')}
                    </EmptyStateBody>
                  </EmptyState>
                ) : (
                  <QuotaProjectsTable projects={projects} tenant={tenantId} />
                )}
              </ListPageBody>
            </Tab>
            <Tab eventKey="thresholds" title={<TabTitleText>{t('Thresholds')}</TabTitleText>}>
              <QuotaThresholdsTable
                tenant={tenantId}
                dimensions={dimensions}
                suggestedDimensions={dimensionSuggestions}
              />
            </Tab>
            <Tab
              eventKey="requests"
              title={
                <>
                  <TabTitleText>{t('Requests')}</TabTitleText>
                  {pendingRequests.length > 0 ? (
                    <Badge isRead>{pendingRequests.length}</Badge>
                  ) : null}
                </>
              }
            >
              <QuotaRequestsTable tenant={tenantId} canReview={false} canWithdraw />
            </Tab>
          </Tabs>
        </StackItem>
      </Stack>
      <QuotaRequestDialog
        isOpen={requestOpen}
        onClose={() => setRequestOpen(false)}
        tenant={tenantId}
        pendingDimensions={pendingRequests
          .map((request) => request.spec?.dimension ?? '')
          .filter(Boolean)}
        suggestedDimensions={dimensionSuggestions}
      />
    </ListPage>
  );
};

export default TenantQuotasPage;
