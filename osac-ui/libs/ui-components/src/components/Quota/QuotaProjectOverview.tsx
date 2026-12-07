import {
  Content,
  Label,
  Progress,
  ProgressMeasureLocation,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import type { QuotaUsageDimension, QuotaUsageProject } from '@osac/types';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  describeQuotaDimension,
  quotaPercent,
  quotaProgressVariant,
  quotaTone,
  quotaToneColor,
} from './quotaDimensions';

interface QuotaProjectOverviewProps {
  projects: readonly QuotaUsageProject[];
}

const PREFERRED_DIMENSIONS = ['compute.vcpus', 'compute.memory_gib'];

const headlineDimensions = (projects: readonly QuotaUsageProject[]): string[] => {
  const seen = new Set<string>();
  for (const project of projects) {
    for (const dimension of project.dimensions) {
      seen.add(dimension.dimension);
    }
  }
  const gpu = [...seen].find((id) => id.startsWith('compute.gpu.'));
  const storage = ['storage.local.gib', 'storage.volumes'].find((id) => seen.has(id));
  return [...PREFERRED_DIMENSIONS, ...(gpu ? [gpu] : []), ...(storage ? [storage] : [])].filter(
    (id) => seen.has(id),
  );
};

const overallPercent = (dimensions: readonly QuotaUsageDimension[]): number | undefined => {
  const percents = dimensions
    .map((dimension) => quotaPercent(dimension.usage, dimension.limit))
    .filter((percent): percent is number => percent !== undefined);
  return percents.length > 0 ? Math.max(...percents) : undefined;
};

const UsageCell = ({ dimension }: { dimension?: QuotaUsageDimension }) => {
  const { t } = useTranslation();
  if (dimension === undefined) {
    return <Content component="p">{t('—')}</Content>;
  }
  const percent = quotaPercent(dimension.usage, dimension.limit);
  if (percent === undefined) {
    return (
      <Label color={quotaToneColor.info} isCompact>
        {t('Blocked')}
      </Label>
    );
  }
  return (
    <Stack>
      <StackItem>
        <Content component="p">
          {dimension.usage.toString()} / {dimension.limit.toString()}
        </Content>
      </StackItem>
      <StackItem>
        <Progress
          value={percent}
          measureLocation={ProgressMeasureLocation.outside}
          size="sm"
          variant={quotaProgressVariant[quotaTone(dimension.usage, dimension.limit)]}
          aria-label={t('{{label}} usage', {
            label: describeQuotaDimension(dimension.dimension).label,
          })}
        />
      </StackItem>
    </Stack>
  );
};

/** One row per project, one meter per headline dimension, plus the tightest percentage. */
const QuotaProjectOverview = ({ projects }: QuotaProjectOverviewProps) => {
  const { t } = useTranslation();
  if (projects.length === 0) {
    return null;
  }
  const dimensions = headlineDimensions(projects);
  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h3" size="lg">
          {t('Projects overview')}
        </Title>
      </StackItem>
      <StackItem>
        <Table aria-label={t('Projects quota overview')} variant="compact">
          <Thead>
            <Tr>
              <Th>{t('Project')}</Th>
              {dimensions.map((dimension) => (
                <Th key={dimension}>{describeQuotaDimension(dimension).label}</Th>
              ))}
              <Th>{t('Overall')}</Th>
            </Tr>
          </Thead>
          <Tbody>
            {projects.map((project) => {
              const byDimension = new Map(
                project.dimensions.map((dimension) => [dimension.dimension, dimension]),
              );
              const overall = overallPercent(project.dimensions);
              return (
                <Tr key={project.project}>
                  <Td>
                    <Content component="p">
                      <strong>{project.project}</strong>
                    </Content>
                  </Td>
                  {dimensions.map((dimension) => (
                    <Td key={dimension}>
                      <UsageCell dimension={byDimension.get(dimension)} />
                    </Td>
                  ))}
                  <Td>
                    {overall === undefined ? (
                      <Content component="p">{t('—')}</Content>
                    ) : (
                      <Progress
                        value={overall}
                        measureLocation={ProgressMeasureLocation.outside}
                        size="sm"
                        aria-label={t('{{project}} overall quota usage', {
                          project: project.project,
                        })}
                      />
                    )}
                  </Td>
                </Tr>
              );
            })}
          </Tbody>
        </Table>
      </StackItem>
    </Stack>
  );
};

export default QuotaProjectOverview;
