import { useEffect, useMemo, useState } from 'react';
import {
  Badge,
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Flex,
  FlexItem,
  FormSelect,
  FormSelectOption,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
} from '@patternfly/react-core';

import { QuotaScope } from '@osac/types';
import {
  useEnabledQuotaServices,
  usePendingQuotaLimitRequests,
  useQuotaDimensions,
  useQuotaUsage,
} from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import {
  describeQuotaDimensions,
  filterQuotaDimensions,
  projectQuotaCeilings,
  projectQuotaRows,
} from '@osac/ui-components/components/Quota/quotaDimensions';
import QuotaLimitsTable from '@osac/ui-components/components/Quota/QuotaLimitsTable';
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
  const [selectedProject, setSelectedProject] = useState('');
  const { data: usage, isLoading, error } = useQuotaUsage(tenantId);
  const { data: pending } = usePendingQuotaLimitRequests(tenantId);
  const pendingRequests = pending?.items ?? [];
  const pendingCount = pending?.total ?? 0;

  const projects = useMemo(
    () => (usage?.projects ?? []).filter((project) => project.project !== ''),
    [usage?.projects],
  );

  useEffect(() => {
    if (projects.length === 0) {
      setSelectedProject('');
      return;
    }
    if (!projects.some((project) => project.project === selectedProject)) {
      setSelectedProject(projects[0].project);
    }
  }, [projects, selectedProject]);

  const projectRows = useMemo(
    () => projectQuotaRows(usage, selectedProject),
    [selectedProject, usage],
  );
  const ceilings = useMemo(
    () => projectQuotaCeilings(usage, selectedProject),
    [selectedProject, usage],
  );

  const dimensionSuggestions = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions([
          ...(usage?.dimensions ?? []).map((dimension) => dimension.dimension),
          ...projects.flatMap((project) =>
            project.dimensions.map((dimension) => dimension.dimension),
          ),
          ...dimensions.map((dimension) => dimension.id),
        ]),
        enabledServices,
      ).map((dimension) => dimension.id),
    [dimensions, enabledServices, projects, usage?.dimensions],
  );

  // A threshold needs a limit to watch, so it only offers the dimensions the
  // tenant usage report already prices with a positive limit.
  const thresholdSuggestions = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions(
          (usage?.dimensions ?? [])
            .filter((dimension) => dimension.limit > 0n)
            .map((dimension) => dimension.dimension),
        ),
        enabledServices,
      ).map((dimension) => dimension.id),
    [enabledServices, usage?.dimensions],
  );

  return (
    <ListPage
      title={t('Quotas')}
      description={t('Tenant ceiling, project limits, warning thresholds, and increase requests.')}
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
                  <QuotaLimitsTable
                    tenant={tenantId}
                    project={selectedProject}
                    scope={QuotaScope.PROJECT}
                    usageDimensions={projectRows}
                    canEdit
                    baselineLimits={ceilings}
                    maxLimits={ceilings}
                    toolbarStart={
                      <Flex
                        alignItems={{ default: 'alignItemsCenter' }}
                        spaceItems={{ default: 'spaceItemsSm' }}
                      >
                        <FlexItem>
                          <Content component="p">{t('Project')}</Content>
                        </FlexItem>
                        <FlexItem>
                          <FormSelect
                            id="tenant-quota-project"
                            value={selectedProject}
                            onChange={(_event, value) => setSelectedProject(value)}
                            aria-label={t('Select project')}
                          >
                            {projects.map((project) => (
                              <FormSelectOption
                                key={project.project}
                                value={project.project}
                                label={project.project}
                              />
                            ))}
                          </FormSelect>
                        </FlexItem>
                      </Flex>
                    }
                  />
                )}
              </ListPageBody>
            </Tab>
            <Tab eventKey="thresholds" title={<TabTitleText>{t('Thresholds')}</TabTitleText>}>
              <QuotaThresholdsTable tenant={tenantId} suggestedDimensions={thresholdSuggestions} />
            </Tab>
            <Tab
              eventKey="requests"
              title={
                <>
                  <TabTitleText>{t('Requests')}</TabTitleText>
                  {pendingCount > 0 ? <Badge isRead>{pendingCount}</Badge> : null}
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
