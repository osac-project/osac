import {
  type ReactElement,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useState,
} from 'react';
import { Alert, Content, FormGroup } from '@patternfly/react-core';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { TypeaheadSelect, type TypeaheadSelectOption } from '@patternfly/react-templates';
import { useField, useFormikContext } from 'formik';

import type { ListParams } from '@osac/ui-components/api/types';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { getVisibleFieldError } from './fieldError';
import { useShowFieldValidationErrors } from './FieldValidationContext';
import { FormFieldHelper } from './FormFieldHelper';
import { type ResourceSelectValue } from './resourceSelectValue';

import './non-clearable-select.css';

type ListService = Parameters<typeof useListResource>[0];

export type { ResourceSelectValue } from './resourceSelectValue';
export { emptyResourceSelectValue } from './resourceSelectValue';

export interface ResourceListItem {
  id: string;
  metadata?: { name?: string; tenant?: string };
}

export interface ResourceSelectFieldProps<TResource extends ResourceListItem = ResourceListItem> {
  name: string;
  label: string;
  fieldId: string;
  service: ListService;
  request?: Pick<ListParams, 'filter' | 'limit'>;
  /** Fetch every candidate page instead of only the first one. */
  fetchAll?: boolean;
  /** Run the list query only when true; the control shows no options while disabled. */
  isQueryEnabled?: boolean;
  /**
   * Item for the current selection that is not part of the fetched list (for
   * example a resource that is still provisioning). It is displayed as the
   * selected option without joining the other options.
   */
  selectedItem?: TResource;
  isRequired?: boolean;
  isDisabled?: boolean;
  labelInfo?: ReactNode;
  labelHelp?: ReactElement;
  description?: string;
  placeholder?: string;
  loadingPlaceholder?: string;
  autoSelectSingleOption?: boolean;
  loadErrorTitle?: string;
  emptyTitle?: string;
  emptyDescription?: string;
  createOption?: { label: string; onSelect: () => void };
  onSelectResource?: (value: ResourceSelectValue, resource?: TResource) => void | Promise<void>;
  /** Client-side filter applied after the list response (e.g. GPU-class). */
  filterItems?: (item: TResource) => boolean;
  /** Label for options and the closed toggle. Defaults to metadata.name. */
  formatOptionLabel?: (item: TResource) => string;
  /**
   * Secondary text under the option label in the open list (PatternFly
   * description). Not shown in the closed toggle.
   */
  getOptionDescription?: (item: TResource) => string | undefined;
  /** When set, matching options stay visible but cannot be selected. */
  getItemDisabledReason?: (item: TResource) => string | undefined;
}

const resourceFromItem = (item: ResourceListItem): ResourceSelectValue => ({
  id: item.id,
  name: item.metadata?.name ?? '',
  tenant: item.metadata?.tenant || undefined,
});

const defaultOptionLabel = (item: ResourceListItem): string => item.metadata?.name ?? item.id;

export const ResourceSelectField = <TResource extends ResourceListItem = ResourceListItem>({
  name,
  label,
  fieldId,
  service,
  request,
  fetchAll = false,
  isQueryEnabled = true,
  selectedItem,
  isRequired = false,
  isDisabled = false,
  labelInfo,
  labelHelp,
  description,
  placeholder = '',
  loadingPlaceholder = 'Loading...',
  autoSelectSingleOption = false,
  loadErrorTitle,
  emptyTitle,
  emptyDescription,
  createOption,
  onSelectResource,
  filterItems,
  formatOptionLabel = defaultOptionLabel,
  getOptionDescription,
  getItemDisabledReason,
}: ResourceSelectFieldProps<TResource>) => {
  const { validateForm } = useFormikContext();
  const [field, meta, helpers] = useField<ResourceSelectValue>(name);
  const [typeaheadKey, setTypeaheadKey] = useState(0);
  // The typeahead keeps its own display state; an external clear of the field
  // value (for example revalidation in a parent) must reset that display.
  const [previousSelectedId, setPreviousSelectedId] = useState(field.value?.id ?? '');
  const selectedId = field.value?.id ?? '';
  if (previousSelectedId !== selectedId) {
    setPreviousSelectedId(selectedId);
    if (previousSelectedId && !selectedId) {
      setTypeaheadKey((key) => key + 1);
    }
  }
  const [validationRequest, setValidationRequest] = useState(0);
  const showValidationErrors = useShowFieldValidationErrors();
  const error = getVisibleFieldError(meta, showValidationErrors);
  // Both hooks run unconditionally; only the selected one fetches. fetchAll
  // pages through the whole candidate list so client-side filtering cannot
  // lose usable results to pagination.
  const pagedListQuery = useListResource(service, request, {
    enabled: !fetchAll && isQueryEnabled,
  });
  const allListQuery = useListAllResources(
    service as Parameters<typeof useListAllResources>[0],
    request?.filter,
    { enabled: fetchAll && isQueryEnabled },
  );
  const {
    data,
    isLoading,
    isFetching,
    isPlaceholderData: listIsPlaceholder,
    error: loadError,
  } = fetchAll ? allListQuery : pagedListQuery;
  const items = useMemo(() => {
    const listed = ((data as { items?: TResource[] } | undefined)?.items ?? []).filter(
      (item) => item.id,
    );
    return filterItems ? listed.filter(filterItems) : listed;
  }, [data, filterItems]);

  const listFailed = Boolean(loadError);
  // keepPreviousData serves the previous filter's list while the new query
  // loads; the placeholder is not this field's data yet.
  const listEmpty = !isLoading && !listIsPlaceholder && !listFailed && items.length === 0;
  const controlDisabled =
    isDisabled || isLoading || listIsPlaceholder || listFailed || (listEmpty && !createOption);
  const effectivePlaceholder = isLoading || listIsPlaceholder ? loadingPlaceholder : placeholder;
  const validated = error ? 'error' : 'default';
  const toggleClassName = autoSelectSingleOption ? 'osac-non-clearable-select' : undefined;

  // Formik's validateForm validates the last-render values snapshot. Calling
  // it directly after setValue can race React's commit and validate the
  // pre-selection values, sticking a stale "required" error over a value that
  // was just selected automatically. Request the post-selection validation
  // through state so it runs from an effect against committed values.
  useEffect(() => {
    if (validationRequest === 0) {
      return;
    }
    void validateForm();
  }, [validateForm, validationRequest]);
  const createLabel = createOption?.label;

  const typeaheadOptions = useMemo<TypeaheadSelectOption[]>(() => {
    const options: TypeaheadSelectOption[] = items.map((item) => {
      const baseLabel = formatOptionLabel(item);
      const disabledReason = getItemDisabledReason?.(item);
      const detail = disabledReason ? undefined : getOptionDescription?.(item);
      return {
        value: item.id,
        content: baseLabel,
        ...(detail ? { description: detail } : {}),
        selected: item.id === selectedId,
        isAriaDisabled: Boolean(disabledReason),
        tooltipProps: disabledReason ? { content: disabledReason } : undefined,
      };
    });
    // A pending selection that is not part of the fetched list still shows as
    // the selected option; it is not offered as a new choice to other values.
    if (
      selectedItem?.id &&
      selectedId === selectedItem.id &&
      !items.some((item) => item.id === selectedItem.id)
    ) {
      options.unshift({
        value: selectedItem.id,
        content: formatOptionLabel(selectedItem),
        selected: true,
      });
    }
    if (createLabel) {
      options.push({ value: -1, content: createLabel, icon: <PlusIcon /> });
    }
    return options;
  }, [
    createLabel,
    formatOptionLabel,
    getItemDisabledReason,
    getOptionDescription,
    items,
    selectedId,
    selectedItem,
  ]);

  const commitSelection = useCallback(
    async (item: TResource) => {
      const resourceValue = resourceFromItem(item);
      await helpers.setValue(resourceValue, false);
      void helpers.setTouched(true, false);
      await onSelectResource?.(resourceValue, item);
      setValidationRequest((tick) => tick + 1);
    },
    [helpers, onSelectResource],
  );

  useEffect(() => {
    if (
      !autoSelectSingleOption ||
      isLoading ||
      isFetching ||
      controlDisabled ||
      items.length !== 1 ||
      selectedId !== ''
    ) {
      return;
    }
    const soleItem = items[0];
    if (getItemDisabledReason?.(soleItem)) {
      return;
    }
    void commitSelection(soleItem);
  }, [
    autoSelectSingleOption,
    commitSelection,
    controlDisabled,
    getItemDisabledReason,
    isFetching,
    isLoading,
    items,
    selectedId,
  ]);

  const applySelection = (item: TResource) => {
    void commitSelection(item);
  };

  return (
    <>
      {listFailed ? (
        <Alert variant="danger" isInline title={loadErrorTitle}>
          {getErrorMessage(loadError)}
        </Alert>
      ) : null}
      {listEmpty && emptyTitle ? (
        <Alert variant="warning" isInline title={emptyTitle}>
          {emptyDescription ? <Content component="p">{emptyDescription}</Content> : null}
        </Alert>
      ) : null}
      <FormGroup
        label={label}
        fieldId={fieldId}
        isRequired={isRequired}
        labelInfo={labelInfo}
        labelHelp={labelHelp}
      >
        <TypeaheadSelect
          key={typeaheadKey}
          id={`${fieldId}-select`}
          initialOptions={typeaheadOptions}
          isDisabled={controlDisabled}
          placeholder={effectivePlaceholder}
          onSelect={(_event, value) => {
            if (value === -1 && createOption) {
              createOption.onSelect();
              setTypeaheadKey((key) => key + 1);
              return;
            }
            const item = items.find((resource) => resource.id === value);
            if (!item || getItemDisabledReason?.(item)) {
              return;
            }
            applySelection(item);
          }}
          onClearSelection={
            autoSelectSingleOption
              ? undefined
              : () => {
                  void helpers.setValue({ id: '', name: '' }, true);
                }
          }
          toggleProps={{
            id: fieldId,
            className: toggleClassName,
            'aria-label': label,
            isDisabled: controlDisabled,
            isFullWidth: true,
            status: validated === 'error' ? 'danger' : undefined,
            'aria-invalid': error ? true : undefined,
            'aria-describedby': error
              ? `${fieldId}-helper-error`
              : description
                ? `${fieldId}-helper-description`
                : undefined,
            'aria-busy': isLoading || undefined,
          }}
        />
        <FormFieldHelper error={error} description={description} fieldId={fieldId} />
      </FormGroup>
    </>
  );
};
