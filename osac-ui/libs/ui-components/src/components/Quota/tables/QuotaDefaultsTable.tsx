import { useMemo, useState } from 'react';
import {
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type QuotaDefaultLimit, QuotaDefaultLimits, QuotaUsage } from '@osac/types';
import { useDeleteResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu from '@osac/ui-components/components/Primitives/ActionsMenu';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaDefaultLimitDialog from '../dialogs/QuotaDefaultLimitDialog';
import QuotaDimensionName from '../shared/QuotaDimensionName';
import type { QuotaDimensionInfo } from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  formatQuotaValue,
  quotaDimensionCatalog,
  quotaDomainLabel,
} from '../utils/quotaDimensions';

interface QuotaDefaultsTableProps {
  dimensions?: readonly QuotaDimensionInfo[];
}

/** Provider defaults: one table row per dimension, with the usual row actions. */
const QuotaDefaultsTable = ({ dimensions }: QuotaDefaultsTableProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const { enabledServices } = useSession();
  const { data, isLoading, error } = useListAllResources(QuotaDefaultLimits);
  const deleteDefault = useDeleteResource(QuotaDefaultLimits, {
    invalidate: [QuotaUsage],
  });
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaDefaultLimit>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaDefaultLimit>();

  const defaults = useMemo(
    () => new Map((data?.items ?? []).map((item) => [item.spec?.dimension ?? '', item])),
    [data?.items],
  );

  const rows = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions([
          ...(dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id),
          ...defaults.keys(),
        ]).filter((info) => info.id !== ''),
        enabledServices,
      ).map((info) => ({ info, item: defaults.get(info.id) })),
    [defaults, dimensions, enabledServices],
  );

  const takenDimensions = useMemo(
    () => (data?.items ?? []).map((item) => item.spec?.dimension ?? '').filter(Boolean),
    [data?.items],
  );

  const openCreate = (dimension?: string) => {
    setEditing(undefined);
    setCreateDimension(dimension);
    setDialogOpen(true);
  };

  const openEdit = (item: QuotaDefaultLimit) => {
    setEditing(item);
    setCreateDimension(undefined);
    setDialogOpen(true);
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Toolbar>
          <ToolbarContent>
            <ToolbarGroup>
              <ToolbarItem>
                <Content component="p">
                  {t('Defaults apply to every tenant that has no override.')}
                </Content>
              </ToolbarItem>
            </ToolbarGroup>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                <Button variant="primary" onClick={() => openCreate()}>
                  {t('Set default limit')}
                </Button>
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error}>
          {rows.length === 0 ? (
            <EmptyState titleText={t('No default limits found')} headingLevel="h2">
              <EmptyStateBody>
                {t('Set a default limit to cap a dimension for every tenant without an override.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Default quota limits')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Dimension')}</Th>
                  <Th>{t('Service')}</Th>
                  <Th>{t('Default limit')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {rows.map(({ info, item }) => (
                  <Tr key={info.id}>
                    <Td dataLabel={t('Dimension')}>
                      <QuotaDimensionName dimension={info.id} secondary="id" />
                    </Td>
                    <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
                    <Td dataLabel={t('Default limit')}>
                      {item?.spec?.value !== undefined
                        ? formatQuotaValue(item.spec.value, info.unit)
                        : t('Not set (0)')}
                    </Td>
                    <Td dataLabel={t('Actions')} isActionCell>
                      <ActionsMenu
                        ariaLabel={t('Actions for {{label}}', { label: info.label })}
                        actions={
                          item
                            ? [
                                { label: t('Edit'), onClick: () => openEdit(item) },
                                {
                                  label: t('Clear'),
                                  isDanger: true,
                                  onClick: () => setDeleting(item),
                                },
                              ]
                            : [{ label: t('Set'), onClick: () => openCreate(info.id) }]
                        }
                      />
                    </Td>
                  </Tr>
                ))}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </StackItem>
      {dialogOpen ? (
        <QuotaDefaultLimitDialog
          onClose={() => setDialogOpen(false)}
          existing={editing}
          takenDimensions={takenDimensions}
          initialDimension={createDimension}
          dimensions={dimensions}
        />
      ) : null}
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          title={t('Clear {{name}}?', {
            name: describeQuotaDimension(deleting.spec?.dimension ?? '').label,
          })}
          confirmLabel={t('Clear')}
          label={t(
            'Clearing the default makes the dimension have limit 0 in every tenant without an override.',
          )}
          errorLabel={t('Failed to clear the default limit')}
          mutation={deleteDefault}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            setDeleting(undefined);
            addToast({ title: t('Default limit cleared'), variant: 'success' });
          }}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaDefaultsTable;
