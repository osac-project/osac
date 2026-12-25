import { useEffect, useMemo, useRef } from 'react';
import { Alert, Button, FormGroup } from '@patternfly/react-core';
import { MultiTypeaheadSelect, type MultiTypeaheadSelectOption } from '@patternfly/react-templates';
import { useField } from 'formik';

import { SecurityGroups } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useListResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { securityGroupFilterForVirtualNetworkList } from '../../networking/networking';

interface SecurityGroupsMultiSelectFieldProps extends ProvisioningFieldControlProps {
  virtualNetworkName: string;
  autoSelectSingleOption?: boolean;
}

const SecurityGroupsMultiSelectField = ({
  name,
  virtualNetworkName,
  autoSelectSingleOption = false,
  isDisabled = false,
}: SecurityGroupsMultiSelectFieldProps) => {
  const { t } = useTranslation();
  const [virtualNetwork] = useField<ResourceSelectValue>(virtualNetworkName);
  const [sgField, , sgHelpers] = useField<ResourceSelectValue[]>(name);
  const virtualNetworkId = virtualNetwork.value?.id ?? '';

  const securityGroupFilter = virtualNetworkId
    ? securityGroupFilterForVirtualNetworkList(virtualNetworkId)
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
  const autoSelectionAttempt = useRef({ virtualNetworkId: '', attempted: false });

  useEffect(() => {
    if (!autoSelectSingleOption) {
      return;
    }

    if (!virtualNetworkId) {
      autoSelectionAttempt.current = { virtualNetworkId: '', attempted: false };
      return;
    }

    if (autoSelectionAttempt.current.virtualNetworkId !== virtualNetworkId) {
      autoSelectionAttempt.current = { virtualNetworkId, attempted: false };
    }

    if (
      autoSelectionAttempt.current.attempted ||
      securityGroupsLoading ||
      securityGroupsFetching ||
      securityGroupsError ||
      !securityGroupsData
    ) {
      return;
    }

    const selectedGroups = sgField.value ?? [];
    if (selectedGroups.length > 0) {
      // A selection from the current list is an intentional existing value. If
      // it is stale after a network change, wait for the network field to clear
      // it before deciding whether this network has a sole selectable group.
      const selectionMatchesCurrentNetwork = selectedGroups.every((selected) =>
        securityGroups.some((group) => group.id === selected.id),
      );
      if (selectionMatchesCurrentNetwork) {
        autoSelectionAttempt.current.attempted = true;
      }
      return;
    }

    autoSelectionAttempt.current.attempted = true;
    if (securityGroupsData.total !== 1 || securityGroups.length !== 1) {
      return;
    }

    const [soleGroup] = securityGroups;
    void sgHelpers.setValue(
      [{ id: soleGroup.id, name: soleGroup.metadata?.name ?? soleGroup.id }],
      false,
    );
  }, [
    autoSelectSingleOption,
    securityGroups,
    securityGroupsData,
    securityGroupsError,
    securityGroupsFetching,
    securityGroupsLoading,
    sgField.value,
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

  const selectedSgIds = useMemo(() => (sgField.value ?? []).map((sg) => sg.id), [sgField.value]);

  const sgMultiSelectOptions = useMemo<MultiTypeaheadSelectOption[]>(
    () =>
      securityGroupOptions.map((option) => ({
        content: option.label,
        value: option.value,
        selected: selectedSgIds.includes(String(option.value)),
      })),
    [securityGroupOptions, selectedSgIds],
  );

  const securityGroupListLoading = Boolean(virtualNetworkId) && securityGroupsLoading;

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
      <FormGroup label={t('Security groups')} fieldId={name}>
        <MultiTypeaheadSelect
          id={name}
          initialOptions={sgMultiSelectOptions}
          placeholder={securityGroupListLoading ? t('Loading...') : t('Select security groups')}
          isDisabled={isDisabled || !virtualNetworkId || securityGroupListLoading}
          noOptionsFoundMessage={(filter) => t('No options found for "{{filter}}"', { filter })}
          onSelectionChange={(_event, selections) => {
            const newValues: ResourceSelectValue[] = (selections as string[]).map((id) => {
              const option = securityGroupOptions.find((group) => group.value === id);
              return { id, name: option?.label ?? id };
            });
            void sgHelpers.setValue(newValues, true);
            void sgHelpers.setTouched(true);
          }}
          toggleProps={{
            id: name,
            'aria-label': t('Security groups'),
            isDisabled: isDisabled || !virtualNetworkId || securityGroupListLoading,
            isFullWidth: true,
            'aria-busy': securityGroupListLoading || undefined,
          }}
        />
      </FormGroup>
    </>
  );
};

export default SecurityGroupsMultiSelectField;
