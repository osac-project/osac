import { useMemo, useState } from 'react';
import {
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Flex,
  FlexItem,
  Label,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { QuotaScope, type QuotaThreshold } from '@osac/types';
import { useDeleteQuotaThreshold, useQuotaThresholds } from '@osac/ui-components/api/v1/quota';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import type { QuotaDimensionInfo } from './quotaDimensions';
import { describeQuotaDimension } from './quotaDimensions';
import QuotaThresholdDialog from './QuotaThresholdDialog';

interface QuotaThresholdsEditorProps {
  tenant: string;
  projects: readonly string[];
  dimensions?: readonly QuotaDimensionInfo[];
}

const scopeLabel = (
  scope: QuotaScope | undefined,
  project: string | undefined,
  t: (key: string) => string,
) => {
  if (scope === QuotaScope.PROJECT) {
    return project ? `${t('Project')}: ${project}` : t('Project');
  }
  return t('Entire tenant');
};

const QuotaThresholdsEditor = ({ tenant, projects, dimensions }: QuotaThresholdsEditorProps) => {
  const { t } = useTranslation();
  const { data, isLoading, error } = useQuotaThresholds(tenant);
  const deleteThreshold = useDeleteQuotaThreshold();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaThreshold>();
  const [deleting, setDeleting] = useState<QuotaThreshold>();

  const thresholds = useMemo(
    () =>
      (data?.items ?? []).slice().sort((left, right) => {
        const leftInfo = describeQuotaDimension(left.spec?.dimension ?? '');
        const rightInfo = describeQuotaDimension(right.spec?.dimension ?? '');
        return leftInfo.label.localeCompare(rightInfo.label);
      }),
    [data?.items],
  );

  if (isLoading) {
    return <Content component="p">{t('Loading warning thresholds…')}</Content>;
  }

  if (error) {
    return (
      <Content component="p">
        {t('Failed to load warning thresholds: {{error}}', { error: getErrorMessage(error) })}
      </Content>
    );
  }

  return (
    <Stack hasGutter>
      <StackItem>
        <Flex
          justifyContent={{ default: 'justifyContentSpaceBetween' }}
          alignItems={{ default: 'alignItemsFlexStart' }}
        >
          <FlexItem>
            <Content component="p">
              {t(
                'A threshold is a percentage of a limit. Crossing it writes a quota warning; the notification publisher that delivers warnings is not part of this backend yet.',
              )}
            </Content>
          </FlexItem>
          <FlexItem>
            <Button
              variant="secondary"
              onClick={() => {
                setEditing(undefined);
                setDialogOpen(true);
              }}
            >
              {t('Set warning threshold')}
            </Button>
          </FlexItem>
        </Flex>
      </StackItem>
      <StackItem>
        {thresholds.length === 0 ? (
          <EmptyState>
            <EmptyStateBody>{t('No warning thresholds are set yet.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label={t('Quota warning thresholds')} variant="compact">
            <Thead>
              <Tr>
                <Th>{t('Scope')}</Th>
                <Th>{t('Dimension')}</Th>
                <Th>{t('Warning at')}</Th>
                <Th>{t('Status')}</Th>
                <Th aria-label={t('Actions')} />
              </Tr>
            </Thead>
            <Tbody>
              {thresholds.map((threshold) => {
                const info = describeQuotaDimension(threshold.spec?.dimension ?? '');
                return (
                  <Tr key={threshold.id}>
                    <Td dataLabel={t('Scope')}>
                      {scopeLabel(threshold.spec?.scope, threshold.metadata?.project, t)}
                    </Td>
                    <Td dataLabel={t('Dimension')}>{info.label}</Td>
                    <Td dataLabel={t('Warning at')}>
                      {t('{{percent}}% of limit', { percent: threshold.spec?.percent ?? 0 })}
                    </Td>
                    <Td dataLabel={t('Status')}>
                      <Label color="green" isCompact>
                        {t('Active')}
                      </Label>
                    </Td>
                    <Td dataLabel={t('Actions')} isActionCell>
                      <Flex gap={{ default: 'gapSm' }}>
                        <Button
                          variant="link"
                          isInline
                          onClick={() => {
                            setEditing(threshold);
                            setDialogOpen(true);
                          }}
                        >
                          {t('Edit')}
                        </Button>
                        <Button
                          variant="link"
                          isInline
                          isDanger
                          onClick={() => setDeleting(threshold)}
                        >
                          {t('Delete')}
                        </Button>
                      </Flex>
                    </Td>
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        )}
      </StackItem>
      <QuotaThresholdDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant}
        projects={projects}
        existing={editing}
        dimensions={dimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          label={t('Deleting this threshold stops warnings for this dimension and scope.')}
          errorLabel={t('Failed to delete the warning threshold')}
          mutation={deleteThreshold}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => setDeleting(undefined)}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaThresholdsEditor;
