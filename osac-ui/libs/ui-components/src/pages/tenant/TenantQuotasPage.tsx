import { useMemo, useState } from 'react';
import {
  Alert,
  Badge,
  Button,
  Card,
  CardBody,
  Content,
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
  useQuotaDimensionSources,
  useQuotaLimitRequests,
  useQuotaUsage,
} from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QuotaAttention from '@osac/ui-components/components/Quota/QuotaAttention';
import QuotaMeasuresTable from '@osac/ui-components/components/Quota/QuotaMeasuresTable';
import QuotaProjectsTable from '@osac/ui-components/components/Quota/QuotaProjectsTable';
import QuotaRequestsTable from '@osac/ui-components/components/Quota/QuotaRequestsTable';
import QuotaThresholdsMatrix from '@osac/ui-components/components/Quota/QuotaThresholdsMatrix';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

type QuotasTabId = 'ceiling' | 'projects' | 'thresholds' | 'requests';

const TenantQuotasPage = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const [activeTab, setActiveTab] = useState<QuotasTabId>('ceiling');
  const { data: usage, isLoading, error } = useQuotaUsage(tenantId);
  const { dimensions: sourceDimensions, error: sourceError } = useQuotaDimensionSources();
  const { data: requests } = useQuotaLimitRequests(tenantId);
  const pendingRequests =
    requests?.items.filter((request) => request.status?.state === QuotaLimitRequestState.PENDING)
      .length ?? 0;

  const projects = useMemo(
    () => (usage?.projects ?? []).filter((project) => project.project !== ''),
    [usage?.projects],
  );

  const dimensionSuggestions = useMemo(
    () => [
      ...(usage?.dimensions ?? []).map((dimension) => dimension.dimension),
      ...projects.flatMap((project) => project.dimensions.map((dimension) => dimension.dimension)),
      ...sourceDimensions.map((dimension) => dimension.id),
    ],
    [projects, sourceDimensions, usage?.dimensions],
  );

  return (
    <ListPage
      title={t('Quotas')}
      description={t('Tenant ceiling, project distribution, and increase requests.')}
      actions={
        <Button variant="secondary" onClick={() => setActiveTab('requests')}>
          {t('Request quota increase')}
        </Button>
      }
    >
      <ListPageBody isLoading={isLoading} error={error}>
        {sourceError ? (
          <Alert isInline variant="danger" title={t('Failed to load quota dimensions')}>
            {getErrorMessage(sourceError)}
          </Alert>
        ) : null}
        {/* The page section is a column flex container; without a block wrapper the tab list collapses to its border. */}
        <div>
          <Tabs
            activeKey={activeTab}
            onSelect={(_event, eventKey) => setActiveTab(String(eventKey) as QuotasTabId)}
            aria-label={t('Tenant quota management')}
          >
            <Tab eventKey="ceiling" title={<TabTitleText>{t('Ceiling')}</TabTitleText>}>
              <Card>
                <CardBody>
                  <Stack hasGutter>
                    <StackItem>
                      <QuotaAttention dimensions={usage?.dimensions ?? []} />
                    </StackItem>
                    <StackItem>
                      <QuotaMeasuresTable dimensions={usage?.dimensions ?? []} />
                    </StackItem>
                  </Stack>
                </CardBody>
              </Card>
            </Tab>
            <Tab eventKey="projects" title={<TabTitleText>{t('Projects')}</TabTitleText>}>
              {projects.length === 0 ? (
                <EmptyState>
                  <EmptyStateBody>
                    {t(
                      'This tenant has no named projects yet. Create a project before dividing the tenant ceiling.',
                    )}
                  </EmptyStateBody>
                </EmptyState>
              ) : (
                <Card>
                  <CardBody>
                    <Stack hasGutter>
                      <StackItem>
                        <Content component="p">
                          {t(
                            'Nested ceilings cannot exceed a parent or the tenant. Lowering below usage keeps existing resources; new provisioning is blocked until usage drops.',
                          )}
                        </Content>
                      </StackItem>
                      <StackItem>
                        <QuotaProjectsTable projects={projects} tenant={tenantId} />
                      </StackItem>
                    </Stack>
                  </CardBody>
                </Card>
              )}
            </Tab>
            <Tab eventKey="thresholds" title={<TabTitleText>{t('Thresholds')}</TabTitleText>}>
              <Card>
                <CardBody>
                  <QuotaThresholdsMatrix dimensions={sourceDimensions} tenant={tenantId} />
                </CardBody>
              </Card>
            </Tab>
            <Tab
              eventKey="requests"
              title={
                <>
                  <TabTitleText>{t('Requests')}</TabTitleText>
                  {pendingRequests > 0 ? <Badge isRead>{pendingRequests}</Badge> : null}
                </>
              }
            >
              <Card>
                <CardBody>
                  <QuotaRequestsTable
                    tenant={tenantId}
                    canReview={false}
                    canWithdraw
                    suggestedDimensions={dimensionSuggestions}
                  />
                </CardBody>
              </Card>
            </Tab>
          </Tabs>
        </div>
      </ListPageBody>
    </ListPage>
  );
};

export default TenantQuotasPage;
