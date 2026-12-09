import { useMemo } from 'react';
import { Stack, StackItem, Title } from '@patternfly/react-core';

import { useQuotaUsage } from '@osac/ui-components/api/v1/quota';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { projectQuotaRows } from './quotaDimensions';
import QuotaUsageTable from './QuotaUsageTable';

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
  const { data, isLoading, error } = useQuotaUsage(tenantId);
  const dimensions = useMemo(() => projectQuotaRows(data, projectName), [data, projectName]);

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
