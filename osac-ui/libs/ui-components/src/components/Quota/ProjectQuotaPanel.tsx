import { useMemo } from 'react';
import { Stack, StackItem, Title } from '@patternfly/react-core';

import { QuotaUsage } from '@osac/types';
import { useGetResource } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaUsageTable from './tables/QuotaUsageTable';
import { projectQuotaRows } from './utils/quotaDimensions';

interface ProjectQuotaPanelProps {
  projectName: string;
  headingLevel?: 'h3' | 'h5';
}

/**
 * Read-only quota consumption for one project, used by the project details
 * page and by the create wizards' review steps. The tenant ceiling is merged
 * with the project state so a project with no usage yet still shows what it
 * may consume instead of an empty panel.
 */
const ProjectQuotaPanel = ({ projectName, headingLevel = 'h5' }: ProjectQuotaPanelProps) => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const { data, isLoading, error } = useGetResource(
    QuotaUsage,
    { tenant: tenantId },
    { enabled: tenantId !== '' },
  );
  const dimensions = useMemo(
    () => projectQuotaRows(data?.report, projectName),
    [data?.report, projectName],
  );

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel={headingLevel}>{t('Quota')}</Title>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          <QuotaUsageTable
            dimensions={dimensions}
            ariaLabel={t('Project quota usage')}
            emptyMessage={t('No quota dimensions are configured for this project yet.')}
            emptyHeadingLevel={headingLevel === 'h3' ? 'h3' : 'h2'}
          />
        </ListPageBody>
      </StackItem>
    </Stack>
  );
};

export default ProjectQuotaPanel;
