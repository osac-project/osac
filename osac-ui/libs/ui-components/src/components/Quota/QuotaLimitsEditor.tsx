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
  Title,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type QuotaLimit, QuotaScope, type QuotaUsageDimension } from '@osac/types';
import { useDeleteQuotaLimit, useQuotaLimits } from '@osac/ui-components/api/v1/quota';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  type QuotaDimensionCeiling,
  type QuotaDimensionInfo,
  describeQuotaDimension,
  quotaStatusLabel,
  quotaTone,
} from './quotaDimensions';
import QuotaLimitDialog from './QuotaLimitDialog';

interface QuotaLimitsEditorProps {
  tenant: string;
  /** Empty for a tenant override, the project path for a project limit. */
  project: string;
  scope: QuotaScope;
  canEdit: boolean;
  title: string;
  description?: string;
  usageDimensions: readonly QuotaUsageDimension[];
  maxDimensions?: readonly QuotaDimensionCeiling[];
  dimensions?: readonly QuotaDimensionInfo[];
}

const scopeOf = (limit: QuotaLimit): QuotaScope =>
  limit.spec?.scope ??
  ((limit.metadata?.project ?? '') === '' ? QuotaScope.TENANT : QuotaScope.PROJECT);

const toneColor = {
  danger: 'red',
  warning: 'orange',
  success: 'green',
  info: 'grey',
} as const;

const QuotaLimitsEditor = ({
  tenant,
  project,
  scope,
  canEdit,
  title,
  description,
  usageDimensions,
  maxDimensions,
  dimensions,
}: QuotaLimitsEditorProps) => {
  const { t } = useTranslation();
  const { data, isLoading, isPlaceholderData, error } = useQuotaLimits(tenant, project);
  const deleteLimit = useDeleteQuotaLimit();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaLimit>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaLimit>();

  const ownLimits = useMemo(
    () =>
      (data?.items ?? []).filter(
        (limit) => (limit.metadata?.project ?? '') === project && scopeOf(limit) === scope,
      ),
    [data?.items, project, scope],
  );

  const limitsByDimension = useMemo(
    () => new Map(ownLimits.map((limit) => [limit.spec?.dimension ?? '', limit])),
    [ownLimits],
  );

  const rows = useMemo(() => {
    const ids = new Set<string>([
      ...usageDimensions.map((dimension) => dimension.dimension),
      ...ownLimits.map((limit) => limit.spec?.dimension ?? ''),
    ]);
    return [...ids]
      .filter(Boolean)
      .map((dimension) => ({
        usageDimension: usageDimensions.find((entry) => entry.dimension === dimension),
        limit: limitsByDimension.get(dimension),
        info: describeQuotaDimension(dimension),
      }))
      .sort((left, right) => left.info.label.localeCompare(right.info.label));
  }, [limitsByDimension, ownLimits, usageDimensions]);

  const suggestedDimensions = rows.map((row) => row.info.id);

  const openCreate = (dimension?: string) => {
    setEditing(undefined);
    setCreateDimension(dimension);
    setDialogOpen(true);
  };

  const openEdit = (limit: QuotaLimit) => {
    setEditing(limit);
    setCreateDimension(undefined);
    setDialogOpen(true);
  };

  const takenDimensions = ownLimits.map((limit) => limit.spec?.dimension ?? '').filter(Boolean);

  if (!tenant) {
    return <Content component="p">{t('Select a tenant to manage its quota limits.')}</Content>;
  }

  if (isLoading || isPlaceholderData) {
    return <Content component="p">{t('Loading quota limits…')}</Content>;
  }

  if (error) {
    return (
      <Content component="p">
        {t('Failed to load quota limits: {{error}}', { error: getErrorMessage(error) })}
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
            <Stack>
              <StackItem>
                <Title headingLevel="h3" size="lg">
                  {title}
                </Title>
              </StackItem>
              {description ? (
                <StackItem>
                  <Content component="p">{description}</Content>
                </StackItem>
              ) : null}
            </Stack>
          </FlexItem>
          {canEdit ? (
            <FlexItem>
              <Button variant="secondary" onClick={() => openCreate()}>
                {t('Set limit')}
              </Button>
            </FlexItem>
          ) : null}
        </Flex>
      </StackItem>
      <StackItem>
        {rows.length === 0 ? (
          <EmptyState>
            <EmptyStateBody>{t('No quota limits are set for this scope yet.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label={title} variant="compact">
            <Thead>
              <Tr>
                <Th>{t('Dimension')}</Th>
                <Th>{t('Own limit')}</Th>
                <Th>{t('Effective limit')}</Th>
                <Th>{t('Usage')}</Th>
                <Th>{t('Status')}</Th>
                {canEdit ? <Th aria-label={t('Actions')} /> : null}
              </Tr>
            </Thead>
            <Tbody>
              {rows.map(({ info, limit, usageDimension }) => {
                const usage = usageDimension?.usage ?? 0n;
                const effective = usageDimension?.limit ?? limit?.spec?.value ?? 0n;
                const tone = quotaTone(usage, effective);
                return (
                  <Tr key={info.id}>
                    <Td dataLabel={t('Dimension')}>{info.label}</Td>
                    <Td dataLabel={t('Own limit')}>
                      {limit?.spec?.value !== undefined
                        ? `${limit.spec.value.toString()} ${info.unit}`
                        : t('Inherited')}
                    </Td>
                    <Td dataLabel={t('Effective limit')}>
                      {effective > 0n ? `${effective.toString()} ${info.unit}` : t('Not set (0)')}
                    </Td>
                    <Td dataLabel={t('Usage')}>{`${usage.toString()} ${info.unit}`}</Td>
                    <Td dataLabel={t('Status')}>
                      <Label color={toneColor[tone]} isCompact>
                        {quotaStatusLabel(t, usage, effective)}
                      </Label>
                    </Td>
                    {canEdit ? (
                      <Td dataLabel={t('Actions')} isActionCell>
                        <Flex gap={{ default: 'gapSm' }}>
                          {limit ? (
                            <>
                              <Button variant="link" isInline onClick={() => openEdit(limit)}>
                                {t('Edit')}
                              </Button>
                              <Button
                                variant="link"
                                isInline
                                isDanger
                                onClick={() => setDeleting(limit)}
                              >
                                {t('Clear')}
                              </Button>
                            </>
                          ) : (
                            <Button variant="link" isInline onClick={() => openCreate(info.id)}>
                              {t('Set')}
                            </Button>
                          )}
                        </Flex>
                      </Td>
                    ) : null}
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        )}
      </StackItem>
      <QuotaLimitDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant}
        project={project}
        scope={scope}
        existing={editing}
        suggestedDimensions={suggestedDimensions}
        takenDimensions={takenDimensions}
        initialDimension={createDimension}
        maxDimensions={maxDimensions}
        catalog={dimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          label={t(
            'Clearing this limit makes the dimension fall back to the next scope in the resolution order.',
          )}
          errorLabel={t('Failed to clear the quota limit')}
          mutation={deleteLimit}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => setDeleting(undefined)}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaLimitsEditor;
