import { type ReactNode, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  Flex,
  FlexItem,
  FormGroup,
  Label,
  LabelGroup,
  SearchInput,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { type AddOnOperator, AddOnOperators } from '@osac/types';

import { cel } from '../../api/cel';
import { useListResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import AddOnOperatorPicker from '../AddOnOperator/AddOnOperatorPicker';
import {
  type OperatorReferenceValue,
  operatorDisabledReason,
  operatorDisplayName,
  requiredDependencyIds,
  resolveOperatorReference,
  toggleOperatorSelection,
} from '../AddOnOperator/operatorSelection';
import { useOperatorSelectionMetadata } from '../AddOnOperator/useOperatorSelectionMetadata';

interface AddOnOperatorFieldProps {
  name: string;
  labelInfo?: ReactNode;
  version?: string;
}

const PAGE_SIZE = 10;

const AddOnOperatorField = ({ name, labelInfo, version }: AddOnOperatorFieldProps) => {
  const { t } = useTranslation();
  const [field, , helpers] = useField<OperatorReferenceValue[]>(name);
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [announcement, setAnnouncement] = useState('');
  const filter = search
    ? cel<AddOnOperator>((builder) =>
        builder.or(
          builder.field('title').contains(search),
          builder.field('metadata.name').contains(search),
        ),
      )
    : undefined;
  const pageQuery = useListResource(AddOnOperators, {
    filter,
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const selected = field.value ?? [];
  const selectedIds = selected.map((reference) => reference.id);
  const pageItems = pageQuery.data?.items ?? [];
  const metadataQuery = useOperatorSelectionMetadata(
    pageItems,
    selectedIds,
    !pageQuery.isFetching && !pageQuery.error,
  );
  const operators = metadataQuery.data ?? pageItems;
  const metadataPending = metadataQuery.isPending;
  const requiredIds = requiredDependencyIds(operators, selectedIds);
  const disabledReasons = Object.fromEntries(
    pageItems.map((operator) => [
      operator.id,
      metadataPending
        ? t('Loading operator details…')
        : operatorDisabledReason(operators, selectedIds, operator.id, version, t),
    ]),
  );
  const error = pageQuery.error || metadataQuery.error;
  const loading = pageQuery.isFetching;
  const total = pageQuery.data?.total ?? 0;

  const toggle = (id: string) => {
    const next = toggleOperatorSelection(operators, selected, id);
    const added = next.filter((reference) => !selectedIds.includes(reference.id));
    const dependencies = added.filter((reference) => reference.id !== id);
    setAnnouncement(
      dependencies.length
        ? t('Added required operators: {{names}}', {
            names: dependencies
              .map((reference) => {
                const operator = operators.find((candidate) => candidate.id === reference.id);
                return operator ? operatorDisplayName(operator) : reference.name || reference.id;
              })
              .join(', '),
          })
        : '',
    );
    void helpers.setValue(next);
  };

  const removeReference = (reference: OperatorReferenceValue) => {
    const operator = resolveOperatorReference(operators, reference);
    if (operator && requiredIds.has(operator.id)) {
      return;
    }
    if (reference.id) {
      toggle(reference.id);
      return;
    }
    setAnnouncement('');
    void helpers.setValue(selected.filter((candidate) => candidate !== reference));
  };

  return (
    <FormGroup
      label={t('Add-on operators')}
      fieldId="catalog-add-on-operators"
      labelInfo={labelInfo}
    >
      <Stack hasGutter>
        <StackItem>
          <Content component="p">
            {t(
              'Choose the operators included with this catalog item. Dependencies are added automatically.',
            )}
          </Content>
        </StackItem>
        <StackItem>
          <Content component="p">
            {selected.length} {t('selected')}
          </Content>
          {selected.length ? (
            <LabelGroup aria-label={t('Selected operators')} numLabels={selected.length}>
              {selected.map((reference, index) => {
                const operator = resolveOperatorReference(operators, reference);
                const displayName = operator
                  ? operatorDisplayName(operator)
                  : reference.name || reference.id;
                const required =
                  metadataPending ||
                  Boolean(metadataQuery.error) ||
                  requiredIds.has(operator?.id || reference.id);
                return (
                  <Label
                    key={`${reference.id}:${reference.tenant}:${reference.project}:${reference.name}:${index}`}
                    color={required ? 'grey' : 'blue'}
                    title={required ? t('Required by another selected operator') : undefined}
                    onClose={required ? undefined : () => removeReference(reference)}
                    closeBtnAriaLabel={t('Remove {{name}}', { name: displayName })}
                  >
                    {displayName}
                  </Label>
                );
              })}
            </LabelGroup>
          ) : null}
        </StackItem>
        <StackItem>
          <span role="status" aria-live="polite">
            {announcement}
          </span>
        </StackItem>
        <StackItem>
          <SearchInput
            id="catalog-add-on-operators"
            aria-label={t('Search add-on operators')}
            placeholder={t('Search add-on operators')}
            value={search}
            onChange={(_event, value) => {
              setSearch(value);
              setPage(1);
            }}
            onClear={() => {
              setSearch('');
              setPage(1);
            }}
          />
        </StackItem>
        {error ? (
          <StackItem>
            <Alert variant="danger" isInline title={t('Could not load add-on operators')}>
              {getErrorMessage(error)}{' '}
              <Button
                variant="link"
                isInline
                onClick={() => {
                  void pageQuery.refetch();
                  void metadataQuery.refetch();
                }}
              >
                {t('Retry')}
              </Button>
            </Alert>
          </StackItem>
        ) : loading ? (
          <StackItem role="status">{t('Loading add-on operators…')}</StackItem>
        ) : total === 0 ? (
          <StackItem>
            {search ? t('No operators match your search') : t('No add-on operators available')}
          </StackItem>
        ) : (
          <StackItem>
            {metadataPending ? <span role="status">{t('Loading operator details…')}</span> : null}
            <AddOnOperatorPicker
              operators={pageItems}
              selectedIds={selectedIds}
              requiredDependencyIds={requiredIds}
              disabledReasons={disabledReasons}
              version={version}
              onToggle={toggle}
            />
          </StackItem>
        )}
        {!error && !loading && total > PAGE_SIZE ? (
          <StackItem>
            <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
              <FlexItem>
                <Button
                  variant="secondary"
                  isDisabled={page === 1}
                  onClick={() => setPage(page - 1)}
                >
                  {t('Previous page')}
                </Button>
              </FlexItem>
              <FlexItem>
                {t('Page {{page}} of {{pages}}', {
                  page,
                  pages: Math.ceil(total / PAGE_SIZE),
                })}
              </FlexItem>
              <FlexItem>
                <Button
                  variant="secondary"
                  isDisabled={page * PAGE_SIZE >= total}
                  onClick={() => setPage(page + 1)}
                >
                  {t('Next page')}
                </Button>
              </FlexItem>
            </Flex>
          </StackItem>
        ) : null}
      </Stack>
    </FormGroup>
  );
};

export default AddOnOperatorField;
