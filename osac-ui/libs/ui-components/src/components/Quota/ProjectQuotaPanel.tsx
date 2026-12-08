import { Content, Stack, StackItem, Title } from '@patternfly/react-core';

import { useQuotaUsage } from '@osac/ui-components/api/v1/quota';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaUsageTable from './QuotaUsageTable';

interface ProjectQuotaPanelProps {
  projectName: string;
}

/**
 * Tenant users get no dedicated quota page: the project overview shows the
 * consumption of the project they are working in.
 */
const ProjectQuotaPanel = ({ projectName }: ProjectQuotaPanelProps) => {
  const { t } = useTranslation();
  const { tenantId } = useSession();
  const { data, isLoading, error } = useQuotaUsage(tenantId);

  const project = data?.projects?.find((entry) => entry.project === projectName);

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h5">{t('Quota')}</Title>
      </StackItem>
      <StackItem>
        {isLoading ? (
          <Content component="p">{t('Loading quota usage…')}</Content>
        ) : error ? (
          <Content component="p">
            {t('Failed to load quota usage: {{error}}', { error: getErrorMessage(error) })}
          </Content>
        ) : (
          <QuotaUsageTable
            dimensions={project?.dimensions ?? []}
            ariaLabel={t('Project quota usage')}
            emptyMessage={t('No quota dimensions are reported for this project.')}
          />
        )}
      </StackItem>
    </Stack>
  );
};

export default ProjectQuotaPanel;
