import { useEffect, useMemo, useRef } from 'react';
import { Alert, Button, FormGroup } from '@patternfly/react-core';
import { MultiTypeaheadSelect, type MultiTypeaheadSelectOption } from '@patternfly/react-templates';
import { useField } from 'formik';

import { SecurityGroups } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useListResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { getVisibleFieldError } from '../../Form/fieldError';
import { useShowFieldValidationErrors } from '../../Form/FieldValidationContext';
import { FormFieldHelper } from '../../Form/FormFieldHelper';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { securityGroupFilterForVirtualNetworkList } from '../../networking/networking';

interface SecurityGroupsMultiSelectFieldProps extends ProvisioningFieldControlProps {
  virtualNetworkName: string;
  project?: string;
  isRequired?: boolean;
}

const SecurityGroupsMultiSelectField = ({
  name,
  virtualNetworkName,
  project = '',
  isRequired = false,
  isDisabled = false,
}: SecurityGroupsMultiSelectFieldProps) => {
  const { t } = useTranslation();
  const [virtualNetwork] = useField<ResourceSelectValue>(virtualNetworkName);
  const [sgField, sgMeta, sgHelpers] = useField<ResourceSelectValue[]>(name);
  const showValidationErrors = useShowFieldValidationErrors();
  const fieldError = getVisibleFieldError(sgMeta, showValidationErrors);
  const virtualNetworkId = virtualNetwork.value?.id ?? '';

  const securityGroupFilter = virtualNetworkId
    ? securityGroupFilterForVirtualNetworkList(virtualNetworkId, project)
    : undefined;
  const {
    data: securityGroupsData,
    isLoading: securityGroupsLoading,
    isFetching: securityGroupsFetching,
    error: securityGroupsError,
    refetch: refetchSecurityGroups,
  } = useListResource(SecurityGroups, securityGroupFilter ? { filter: securityGroupFilter } : {}, {
    enabled: Boolean(virtualNetworkId),
  });

  const securityGroups = useMemo(() => securityGroupsData?.items ?? [], [securityGroupsData]);
  const selectedSecurityGroups = useMemo(() => sgField.value ?? [], [sgField.value]);

  const selectionScope = `${project}\u0000${virtualNetworkId}`;
  const previousScopeRef = useRef(selectionScope);
  const selectionHandledRef = useRef(false);
  const userInteractedRef = useRef(false);
  const autoSelectedRef = useRef<{ scope: string; id: string } | null>(null);

  // Auto-select only when exactly one eligible group is available once per
  // project + virtual-network scope. With several eligible groups the user must
  // choose; existing valid selections are preserved, stale selections after a
  // scope change are pruned, and an explicit user clear is never overridden.
  useEffect(() => {
    if (previousScopeRef.current !== selectionScope) {
      previousScopeRef.current = selectionScope;
      selectionHandledRef.current = false;
      userInteractedRef.current = false;
      autoSelectedRef.current = null;
    }
    const autoSelected = autoSelectedRef.current;
    if (
      selectionHandledRef.current &&
      autoSelected?.scope === selectionScope &&
      !userInteractedRef.current &&
      selectedSecurityGroups.length === 0
    ) {
      // The selected virtual network clears security groups while the new
      // scope loads. If that externally clears an automatic sole selection
      // before the user has interacted with this field, consider it again.
      selectionHandledRef.current = false;
      autoSelectedRef.current = null;
    }
    if (
      isDisabled ||
      !virtualNetworkId ||
      securityGroupsLoading ||
      securityGroupsFetching ||
      securityGroupsError ||
      !securityGroupsData ||
      selectionHandledRef.current
    ) {
      return;
    }

    const availableGroups = new Map(securityGroups.map((group) => [group.id, group]));
    const keptSelections = selectedSecurityGroups
      .filter((group) => availableGroups.has(group.id))
      .map((group) => ({
        id: group.id,
        name: availableGroups.get(group.id)?.metadata?.name ?? group.name ?? group.id,
      }));
    if (keptSelections.length > 0) {
      selectionHandledRef.current = true;
      if (keptSelections.length !== selectedSecurityGroups.length) {
        void sgHelpers.setValue(keptSelections, true);
      }
      return;
    }

    const soleGroup = securityGroups.length === 1 ? securityGroups[0] : undefined;
    if (soleGroup) {
      selectionHandledRef.current = true;
      autoSelectedRef.current = { scope: selectionScope, id: soleGroup.id };
      void sgHelpers.setValue(
        [{ id: soleGroup.id, name: soleGroup.metadata?.name ?? soleGroup.id }],
        true,
      );
      return;
    }

    if (selectedSecurityGroups.length > 0) {
      selectionHandledRef.current = true;
      void sgHelpers.setValue([], true);
      return;
    }

    if (securityGroups.length > 1) {
      selectionHandledRef.current = true;
    }
  }, [
    isDisabled,
    securityGroups,
    securityGroupsData,
    securityGroupsError,
    securityGroupsFetching,
    securityGroupsLoading,
    selectedSecurityGroups,
    selectionScope,
    sgHelpers,
    virtualNetworkId,
  ]);

  const securityGroupOptions = useMemo(
    () =>
      securityGroups.map((group) => ({
        value: group.id,
        label: group.metadata?.name ?? group.id,
      })),
    [securityGroups],
  );

  const selectedSgIds = useMemo(
    () => selectedSecurityGroups.map((sg) => sg.id),
    [selectedSecurityGroups],
  );

  const sgMultiSelectOptions = useMemo<MultiTypeaheadSelectOption[]>(
    () =>
      securityGroupOptions.map((option) => ({
        content: option.label,
        value: option.value,
        selected: selectedSgIds.includes(String(option.value)),
      })),
    [securityGroupOptions, selectedSgIds],
  );

  const securityGroupListLoading =
    Boolean(virtualNetworkId) && (securityGroupsLoading || securityGroupsFetching);

  return (
    <>
      {securityGroupsError ? (
        <Alert variant="danger" isInline title={t('Could not load security groups')}>
          <Button
            variant="link"
            isInline
            onClick={() => {
              void refetchSecurityGroups();
            }}
          >
            {t('Retry')}
          </Button>
        </Alert>
      ) : null}
      <FormGroup label={t('Security groups')} fieldId={name} isRequired={isRequired}>
        <MultiTypeaheadSelect
          id={name}
          initialOptions={sgMultiSelectOptions}
          placeholder={securityGroupListLoading ? t('Loading...') : t('Select security groups')}
          isDisabled={isDisabled || !virtualNetworkId || securityGroupListLoading}
          noOptionsFoundMessage={(filter) => t('No options found for "{{filter}}"', { filter })}
          onSelectionChange={async (_event, selections) => {
            userInteractedRef.current = true;
            autoSelectedRef.current = null;
            const newValues: ResourceSelectValue[] = (selections as string[]).map((id) => {
              const option = securityGroupOptions.find((group) => group.value === id);
              return { id, name: option?.label ?? id };
            });
            await sgHelpers.setValue(newValues, true);
            await sgHelpers.setTouched(true, false);
          }}
          onToggle={(open) => {
            if (!open) {
              void sgHelpers.setTouched(true);
            }
          }}
          toggleProps={{
            id: name,
            'aria-label': t('Security groups'),
            isDisabled: isDisabled || !virtualNetworkId || securityGroupListLoading,
            isFullWidth: true,
            status: fieldError ? 'danger' : undefined,
            'aria-invalid': fieldError ? true : undefined,
            'aria-describedby': fieldError ? `${name}-helper-error` : undefined,
            'aria-busy': securityGroupListLoading || undefined,
          }}
        />
        <FormFieldHelper error={fieldError} fieldId={name} />
      </FormGroup>
    </>
  );
};

export default SecurityGroupsMultiSelectField;
