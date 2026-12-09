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

import { AddOnOperators } from '@osac/types';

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

interface AddOnOperatorFieldProps {
  name: string;
  labelInfo?: ReactNode;
  version?: string;
}

const PAGE_SIZE = 10;
// Fulfillment caps a list response at 1000; dependencies may be outside the visible page.
const OPERATOR_LIST_LIMIT = 1000;

const AddOnOperatorField = ({ name, labelInfo, version }: AddOnOperatorFieldProps) => {
  const { t } = useTranslation();
  const [field, , helpers] = useField<OperatorReferenceValue[]>(name);
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [announcement, setAnnouncement] = useState('');
  // Selection checks need dependencies and exclusions across every picker page.
  const { data, error, isFetching, isPending, refetch } = useListResource(AddOnOperators, {
    limit: OPERATOR_LIST_LIMIT,
    offset: 0,
  });
  const selected = field.value ?? [];
  const selectedIds = selected.map((reference) => reference.id);
  const operators = data?.items ?? [];
  const isIncomplete = Boolean(data && data.total > operators.length);
  const searchTerm = search.toLowerCase();
  const matches = searchTerm
    ? operators.filter(
        (operator) =>
          operator.title.toLowerCase().includes(searchTerm) ||
          operator.metadata?.name.toLowerCase().includes(searchTerm),
      )
    : operators;
  const pageItems = matches.slice((page - 1) * PAGE_SIZE, page * PAGE_SIZE);
  const requiredIds = requiredDependencyIds(operators, selectedIds);
  const disabledReasons = Object.fromEntries(
    pageItems.map((operator) => [
      operator.id,
      operatorDisabledReason(operators, selectedIds, operator.id, version, t),
    ]),
  );
  const loading = isFetching;
  const total = matches.length;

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
                  isPending ||
                  Boolean(error) ||
                  isIncomplete ||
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
                  void refetch();
                }}
              >
                {t('Retry')}
              </Button>
            </Alert>
          </StackItem>
        ) : isIncomplete ? (
          <StackItem>
            <Alert variant="danger" isInline title={t('Could not load all add-on operators')}>
              {t('The operator list is too large to configure in this form.')}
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
        {!error && !isIncomplete && !loading && total > PAGE_SIZE ? (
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
