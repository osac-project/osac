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

import type { QuotaDefaultLimit } from '@osac/types';
import { useDeleteQuotaDefaultLimit, useQuotaDefaults } from '@osac/ui-components/api/v1/quota';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDefaultLimitDialog from './QuotaDefaultLimitDialog';
import type { QuotaDimensionInfo } from './quotaDimensions';
import { describeQuotaDimension, quotaDimensionCatalog } from './quotaDimensions';

interface QuotaDefaultsEditorProps {
  dimensions?: readonly QuotaDimensionInfo[];
}

const QuotaDefaultsEditor = ({ dimensions }: QuotaDefaultsEditorProps) => {
  const { t } = useTranslation();
  const { data, isLoading, error } = useQuotaDefaults();
  const deleteDefault = useDeleteQuotaDefaultLimit();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaDefaultLimit>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaDefaultLimit>();

  const rows = useMemo(() => {
    const defaults = new Map((data?.items ?? []).map((item) => [item.spec?.dimension ?? '', item]));
    const ids = new Set<string>([
      ...(dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id),
      ...defaults.keys(),
    ]);
    return [...ids]
      .filter(Boolean)
      .map((id) => ({ info: describeQuotaDimension(id), item: defaults.get(id) }))
      .sort((left, right) => left.info.label.localeCompare(right.info.label));
  }, [data?.items, dimensions]);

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

  const takenDimensions = useMemo(
    () => (data?.items ?? []).map((item) => item.spec?.dimension ?? '').filter(Boolean),
    [data?.items],
  );

  if (isLoading) {
    return <Content component="p">{t('Loading default limits…')}</Content>;
  }

  if (error) {
    return (
      <Content component="p">
        {t('Failed to load default limits: {{error}}', { error: getErrorMessage(error) })}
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
                'Default limits apply to every tenant that has no override. Unset dimensions have limit 0, so provisioning that consumes them is refused.',
              )}
            </Content>
          </FlexItem>
          <FlexItem>
            <Button variant="secondary" onClick={() => openCreate()}>
              {t('Set default limit')}
            </Button>
          </FlexItem>
        </Flex>
      </StackItem>
      <StackItem>
        {rows.length === 0 ? (
          <EmptyState>
            <EmptyStateBody>{t('No quota dimensions are known yet.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label={t('Default quota limits')} variant="compact">
            <Thead>
              <Tr>
                <Th>{t('Dimension')}</Th>
                <Th>{t('Default limit')}</Th>
                <Th>{t('Status')}</Th>
                <Th aria-label={t('Actions')} />
              </Tr>
            </Thead>
            <Tbody>
              {rows.map(({ info, item }) => (
                <Tr key={info.id}>
                  <Td dataLabel={t('Dimension')}>
                    <Stack>
                      <StackItem>{info.label}</StackItem>
                      <StackItem>
                        <Content component="small">{info.id}</Content>
                      </StackItem>
                    </Stack>
                  </Td>
                  <Td dataLabel={t('Default limit')}>
                    {item?.spec?.value !== undefined
                      ? `${item.spec.value.toString()} ${info.unit}`
                      : t('Not set (0)')}
                  </Td>
                  <Td dataLabel={t('Status')}>
                    <Label color={item ? 'green' : 'grey'} isCompact>
                      {item ? t('Configured') : t('No default')}
                    </Label>
                  </Td>
                  <Td dataLabel={t('Actions')} isActionCell>
                    <Flex gap={{ default: 'gapSm' }}>
                      {item ? (
                        <>
                          <Button variant="link" isInline onClick={() => openEdit(item)}>
                            {t('Edit')}
                          </Button>
                          <Button
                            variant="link"
                            isInline
                            isDanger
                            onClick={() => setDeleting(item)}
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
                </Tr>
              ))}
            </Tbody>
          </Table>
        )}
      </StackItem>
      <QuotaDefaultLimitDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        existing={editing}
        takenDimensions={takenDimensions}
        initialDimension={createDimension}
        dimensions={dimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          label={t(
            'Clearing the default makes the dimension have limit 0 in every tenant without an override.',
          )}
          errorLabel={t('Failed to clear the default limit')}
          mutation={deleteDefault}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => setDeleting(undefined)}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaDefaultsEditor;
