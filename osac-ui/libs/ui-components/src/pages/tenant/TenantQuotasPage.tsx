import { useMemo, useState } from 'react';
import {
  Alert,
  Button,
  Card,
  CardBody,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  Tab,
  TabTitleText,
  Tabs,
  Title,
} from '@patternfly/react-core';

import { QuotaScope } from '@osac/types';
import { useQuotaDimensionSources, useQuotaUsage } from '@osac/ui-components/api/v1/quota';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import type { QuotaDimensionCeiling } from '@osac/ui-components/components/Quota/quotaDimensions';
import QuotaLimitsEditor from '@osac/ui-components/components/Quota/QuotaLimitsEditor';
import QuotaProjectOverview from '@osac/ui-components/components/Quota/QuotaProjectOverview';
import QuotaRequestsTable from '@osac/ui-components/components/Quota/QuotaRequestsTable';
import QuotaThresholdsEditor from '@osac/ui-components/components/Quota/QuotaThresholdsEditor';
import QuotaUsageGrid from '@osac/ui-components/components/Quota/QuotaUsageGrid';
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

  const projects = useMemo(
    () => (usage?.projects ?? []).filter((project) => project.project !== ''),
    [usage?.projects],
  );
  const projectNames = projects.map((project) => project.project);

  const tenantCeilings = useMemo(
    () =>
      new Map((usage?.dimensions ?? []).map((dimension) => [dimension.dimension, dimension.limit])),
    [usage?.dimensions],
  );

  /**
   * The effective ceiling of a project is the tenant limit tightened by every
   * ancestor project limit. The usage report only lists a dimension in a
   * project when that project has its own limit or usage, so walk the
   * ancestors and start from the tenant report instead of trusting the
   * parent's own dimension list.
   */
  const maxDimensionsFor = (projectName: string): QuotaDimensionCeiling[] => {
    const ceilings = new Map(tenantCeilings);
    const segments = projectName.split('.');
    for (let index = 1; index < segments.length; index += 1) {
      const ancestorName = segments.slice(0, index).join('.');
      const ancestor = projects.find((candidate) => candidate.project === ancestorName);
      for (const dimension of ancestor?.dimensions ?? []) {
        const current = ceilings.get(dimension.dimension);
        if (current === undefined) {
          continue;
        }
        if (dimension.limit < current) {
          ceilings.set(dimension.dimension, dimension.limit);
        }
      }
    }
    return [...ceilings.entries()].map(([dimension, limit]) => ({
      dimension,
      limit,
      usage: 0n,
    }));
  };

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
      description={t(
        'Your tenant ceiling, how it is divided between projects, warning thresholds, and increase requests.',
      )}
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
              <Stack hasGutter>
                <StackItem>
                  <Card>
                    <CardBody>
                      <Stack hasGutter>
                        <StackItem>
                          <Title headingLevel="h3" size="lg">
                            {t('Tenant ceiling')}
                          </Title>
                        </StackItem>
                        <StackItem>
                          <QuotaUsageGrid dimensions={usage?.dimensions ?? []} />
                        </StackItem>
                      </Stack>
                    </CardBody>
                  </Card>
                </StackItem>
                <StackItem>
                  <Card>
                    <CardBody>
                      <QuotaLimitsEditor
                        dimensions={sourceDimensions}
                        tenant={tenantId}
                        project=""
                        scope={QuotaScope.TENANT}
                        canEdit={false}
                        title={t('Tenant overrides set by the provider')}
                        description={t(
                          'The Cloud Provider Admin sets these overrides. Ask for an increase when a dimension is too small.',
                        )}
                        usageDimensions={usage?.dimensions ?? []}
                      />
                    </CardBody>
                  </Card>
                </StackItem>
              </Stack>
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
                <Stack hasGutter>
                  <StackItem>
                    <Card>
                      <CardBody>
                        <QuotaProjectOverview projects={projects} />
                      </CardBody>
                    </Card>
                  </StackItem>
                  {projects.map((project) => {
                    const maxDimensions = maxDimensionsFor(project.project);
                    return (
                      <StackItem key={project.project}>
                        <Card>
                          <CardBody>
                            <Stack hasGutter>
                              <StackItem>
                                <QuotaUsageGrid dimensions={project.dimensions} />
                              </StackItem>
                              <StackItem>
                                <QuotaLimitsEditor
                                  dimensions={sourceDimensions}
                                  tenant={tenantId}
                                  project={project.project}
                                  scope={QuotaScope.PROJECT}
                                  canEdit
                                  title={t('Project limits: {{project}}', {
                                    project: project.project,
                                  })}
                                  description={t(
                                    'A project limit caps this project and its subtree. It cannot exceed the tenant ceiling or an ancestor project limit.',
                                  )}
                                  usageDimensions={project.dimensions}
                                  maxDimensions={maxDimensions}
                                />
                              </StackItem>
                            </Stack>
                          </CardBody>
                        </Card>
                      </StackItem>
                    );
                  })}
                </Stack>
              )}
            </Tab>
            <Tab eventKey="thresholds" title={<TabTitleText>{t('Thresholds')}</TabTitleText>}>
              <Card>
                <CardBody>
                  <QuotaThresholdsEditor
                    dimensions={sourceDimensions}
                    tenant={tenantId}
                    projects={projectNames}
                  />
                </CardBody>
              </Card>
            </Tab>
            <Tab eventKey="requests" title={<TabTitleText>{t('Requests')}</TabTitleText>}>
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
