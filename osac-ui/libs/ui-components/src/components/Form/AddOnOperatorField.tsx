import { type ReactNode, useEffect, useId, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  FormGroup,
  Label,
  LabelGroup,
  Pagination,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { type AddOnOperator, AddOnOperators, ClusterVersions } from '@osac/types';

import { cel } from '../../api/cel';
import { useGetResource, useListResource } from '../../api/use-resource';
import { CLUSTER_VERSION_ACTIVE_LIST_FILTER } from '../../api/v1/cluster-versions';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import AddOnOperatorPicker from '../AddOnOperator/AddOnOperatorPicker';
import {
  type OperatorReferenceValue,
  operatorDisabledReason,
  operatorDisplayName,
  requiredDependencyIds,
  resolveOperatorReference,
  selectedReferencesWithDependencies,
  toggleOperatorSelection,
} from '../AddOnOperator/operatorSelection';
import { useOperatorSelectionMetadata } from '../AddOnOperator/useOperatorSelectionMetadata';
import DebounceSearchInput from '../Primitives/DebounceSearchInput';

interface AddOnOperatorFieldProps {
  name: string;
  labelInfo?: ReactNode;
  versionId?: string;
  versionName?: string;
  readOnly?: boolean;
  description?: string;
  serverError?: string;
  onSelectionChange?: () => void;
  onChangeVersion?: () => void;
  orderMode?: boolean;
}

const PAGE_SIZE = 10;

const AddOnOperatorField = ({
  name,
  labelInfo,
  versionId,
  versionName,
  readOnly = false,
  description,
  serverError,
  onSelectionChange,
  onChangeVersion,
  orderMode = false,
}: AddOnOperatorFieldProps) => {
  const { t } = useTranslation();
  const [field, , helpers] = useField<OperatorReferenceValue[]>(name);
  const [search, setSearch] = useState('');
  const [page, setPage] = useState(1);
  const [announcement, setAnnouncement] = useState('');
  const serverErrorId = useId();
  const versionById = useGetResource(
    ClusterVersions,
    { id: versionId ?? '' },
    { enabled: Boolean(versionId) },
  );
  const versionByName = useListResource(
    ClusterVersions,
    { filter: CLUSTER_VERSION_ACTIVE_LIST_FILTER },
    { enabled: Boolean(versionName) },
  );
  const versionError = versionId ? versionById.error : versionByName.error;
  const version = versionError
    ? undefined
    : versionId
      ? versionById.data?.object?.spec?.version
      : versionByName.data?.items.find((item) => item.metadata?.name === versionName)?.spec
          ?.version;
  const filter = search
    ? cel<AddOnOperator>((builder) =>
        builder.or(
          builder.field('title').contains(search),
          builder.field('metadata.name').contains(search),
        ),
      )
    : undefined;
  const pageQuery = useListResource(
    AddOnOperators,
    { filter, limit: PAGE_SIZE, offset: (page - 1) * PAGE_SIZE },
    { enabled: !readOnly },
  );
  const selected = field.value ?? [];
  const pageLoading = !readOnly && (pageQuery.isPending || pageQuery.isPlaceholderData);
  const pageItems = readOnly || pageLoading ? [] : (pageQuery.data?.items ?? []);
  const metadata = useOperatorSelectionMetadata(
    pageItems,
    selected,
    readOnly ? selected.length > 0 : !pageLoading && !pageQuery.error,
  );
  const { operators } = metadata;
  const selectedIds = selected.map(
    (reference) => reference.id || resolveOperatorReference(operators, reference)?.id || '',
  );
  const error = (readOnly ? undefined : pageQuery.error) || metadata.error;
  const total = pageQuery.data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const pageOutOfRange = Boolean(
    !readOnly && !pageLoading && !pageQuery.error && pageQuery.data && page > lastPage,
  );
  const loading = !readOnly && (pageLoading || pageOutOfRange || metadata.isLoading);

  useEffect(() => {
    if (pageOutOfRange) {
      setPage(lastPage);
    }
  }, [lastPage, pageOutOfRange]);

  const requiredIds = requiredDependencyIds(operators, selectedIds);
  const includedIds = [...new Set([...selectedIds, ...requiredIds])];
  const disabledReasons = Object.fromEntries(
    pageItems.map((operator) => [
      operator.id,
      operatorDisabledReason(operators, includedIds, operator.id, version, t),
    ]),
  );
  const displayReferences = selectedReferencesWithDependencies(operators, selected, requiredIds);

  const toggle = (id: string) => {
    const next = toggleOperatorSelection(operators, selected, id);
    const dependencies = next.filter(
      (reference) => reference.id !== id && !selected.includes(reference),
    );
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
    onSelectionChange?.();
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
    onSelectionChange?.();
  };

  return (
    <FormGroup
      label={t('Add-on operators')}
      fieldId={readOnly ? 'order-add-on-operators' : 'catalog-add-on-operators'}
      labelInfo={labelInfo}
    >
      <Stack hasGutter>
        {versionError ? (
          <StackItem>
            <Alert variant="warning" isInline title={t('Could not load cluster version details')}>
              {getErrorMessage(versionError)}{' '}
              <Button
                variant="link"
                isInline
                onClick={() => void (versionId ? versionById.refetch() : versionByName.refetch())}
              >
                {t('Retry')}
              </Button>
            </Alert>
          </StackItem>
        ) : null}
        <StackItem>
          {orderMode && (readOnly || displayReferences.length > 0) ? (
            <Title headingLevel="h3" size="md">
              {t('Included operators')}
            </Title>
          ) : null}
          <Content component="p">
            {description ??
              t(
                'Choose the operators included with this catalog item. Dependencies are added automatically.',
              )}
          </Content>
        </StackItem>
        <StackItem>
          <Content component="p">
            {displayReferences.length} {t('selected')}
          </Content>
          {displayReferences.length ? (
            <LabelGroup aria-label={t('Selected operators')} numLabels={displayReferences.length}>
              {displayReferences.map((reference, index) => {
                const operator = resolveOperatorReference(operators, reference);
                const displayName = operator
                  ? operatorDisplayName(operator)
                  : reference.name || reference.id;
                const required = requiredIds.has(operator?.id || reference.id);
                return (
                  <Label
                    key={`${reference.id}:${reference.tenant}:${reference.project}:${reference.name}:${index}`}
                    color={required ? 'grey' : 'blue'}
                    title={required ? t('Required by another selected operator') : undefined}
                    onClose={
                      readOnly || required || loading || error
                        ? undefined
                        : () => removeReference(reference)
                    }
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
        {serverError ? (
          <StackItem>
            <Alert id={serverErrorId} variant="danger" isInline title={serverError} />
          </StackItem>
        ) : null}
        {!readOnly ? (
          <StackItem>
            {orderMode ? (
              <Title headingLevel="h3" size="md">
                {t('Available operators')}
              </Title>
            ) : null}
            <DebounceSearchInput
              id="catalog-add-on-operators"
              aria-label={t('Search add-on operators')}
              placeholder={t('Search add-on operators')}
              value={search}
              onChange={(value) => {
                setSearch(value);
                setPage(1);
              }}
            />
          </StackItem>
        ) : null}
        {error ? (
          <StackItem>
            <Alert variant="danger" isInline title={t('Could not load add-on operators')}>
              {getErrorMessage(error)}{' '}
              <Button
                variant="link"
                isInline
                onClick={() => {
                  void (pageQuery.error ? pageQuery.refetch() : metadata.refetch());
                }}
              >
                {t('Retry')}
              </Button>
            </Alert>
          </StackItem>
        ) : loading ? (
          <StackItem role="status">{t('Loading add-on operators…')}</StackItem>
        ) : readOnly ? (
          <StackItem>
            {selected.length ? (
              <>
                {metadata.isLoading ? (
                  <span role="status">{t('Loading operator details…')}</span>
                ) : null}
                <AddOnOperatorPicker
                  operators={operators.filter((operator) => includedIds.includes(operator.id))}
                  selectedIds={includedIds}
                  requiredDependencyIds={requiredIds}
                  disabledReasons={{}}
                  version={version}
                  readOnly
                  serverErrorId={serverError ? serverErrorId : undefined}
                  onChangeVersion={onChangeVersion}
                  onToggle={toggle}
                />
              </>
            ) : (
              t('No operators included')
            )}
          </StackItem>
        ) : total === 0 ? (
          <StackItem>
            {search ? t('No operators match your search') : t('No add-on operators available')}
          </StackItem>
        ) : (
          <StackItem>
            <AddOnOperatorPicker
              operators={pageItems}
              selectedIds={includedIds}
              requiredDependencyIds={requiredIds}
              disabledReasons={disabledReasons}
              version={version}
              serverErrorId={serverError ? serverErrorId : undefined}
              onChangeVersion={onChangeVersion}
              onToggle={toggle}
            />
          </StackItem>
        )}
        {!readOnly ? (
          <StackItem>
            <Pagination
              widgetId="catalog-add-on-operators"
              isStatic
              itemCount={total}
              page={page}
              perPage={PAGE_SIZE}
              perPageOptions={[]}
              isDisabled={pageLoading || pageOutOfRange || Boolean(pageQuery.error)}
              titles={{
                paginationAriaLabel: t('Add-on operator pagination'),
                currPageAriaLabel: t('Current page'),
                toFirstPageAriaLabel: t('First page'),
                toPreviousPageAriaLabel: t('Previous page'),
                toNextPageAriaLabel: t('Next page'),
                toLastPageAriaLabel: t('Last page'),
                ofWord: t('of'),
              }}
              onSetPage={(event, nextPage) => {
                event.preventDefault();
                setPage(nextPage);
              }}
            />
          </StackItem>
        ) : null}
      </Stack>
    </FormGroup>
  );
};

export default AddOnOperatorField;
