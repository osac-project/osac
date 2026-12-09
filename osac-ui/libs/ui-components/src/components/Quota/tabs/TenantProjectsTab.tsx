import { useEffect, useMemo, useState } from 'react';
import { EmptyState, EmptyStateBody } from '@patternfly/react-core';

import { QuotaScope, QuotaUsage } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaLimitsTable from '../tables/QuotaLimitsTable';
import { projectQuotaCeilings, projectQuotaRows } from '../utils/quotaDimensions';

const TenantProjectsTab = () => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const [selectedProject, setSelectedProject] = useState('');
  const { data, isLoading, error } = useGetResource(
    QuotaUsage,
    { tenant: tenantId },
    { enabled: tenantId !== '' },
  );
  const usage = data?.report;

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

  return (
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
            <ProjectFilter
              mode="single"
              selected={[selectedProject]}
              onChange={(values) => setSelectedProject(values[0] ?? '')}
              syncUrl={false}
              includeRoot={false}
            />
          }
        />
      )}
    </ListPageBody>
  );
};

export default TenantProjectsTab;
