import { useEffect, useMemo, useRef } from 'react';
import { Alert, Button, Content, FormGroup } from '@patternfly/react-core';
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
}

const SecurityGroupsMultiSelectField = ({
  name,
  virtualNetworkName,
  isDisabled = false,
}: SecurityGroupsMultiSelectFieldProps) => {
  const { t } = useTranslation();
  const [virtualNetwork] = useField<ResourceSelectValue>(virtualNetworkName);
  const [sgField, sgMeta, sgHelpers] = useField<ResourceSelectValue[]>(name);
  const setSecurityGroups = sgHelpers.setValue;
  const showValidationErrors = useShowFieldValidationErrors();
  const fieldError = getVisibleFieldError(sgMeta, showValidationErrors);
  const virtualNetworkId = virtualNetwork.value?.id ?? '';

  const securityGroupFilter = virtualNetworkId
    ? securityGroupFilterForVirtualNetworkList(virtualNetworkId)
    : undefined;
  const {
    data: securityGroupsData,
    isLoading: securityGroupsLoading,
    isFetching: securityGroupsFetching,
    isPlaceholderData: securityGroupsPlaceholder,
    error: securityGroupsError,
    refetch: refetchSecurityGroups,
  } = useListResource(SecurityGroups, securityGroupFilter ? { filter: securityGroupFilter } : {}, {
    enabled: Boolean(virtualNetworkId),
  });

  const securityGroups = useMemo(() => securityGroupsData?.items ?? [], [securityGroupsData]);
  const selectedSecurityGroups = useMemo(() => sgField.value ?? [], [sgField.value]);
  // keepPreviousData serves the previous network's list while the scoped
  // query loads; that placeholder is not this scope's data yet.
  const securityGroupListLoading =
    Boolean(virtualNetworkId) &&
    (securityGroupsLoading || securityGroupsFetching || securityGroupsPlaceholder);
  const securityGroupListEmpty =
    Boolean(virtualNetworkId) &&
    !securityGroupListLoading &&
    !securityGroupsError &&
    Boolean(securityGroupsData) &&
    securityGroups.length === 0;

  // Chips are always clearable, so an explicit removal of every selection is
  // a user decision this scope must keep: without this flag the sole-group
  // auto-select would immediately re-select what the user just removed.
  const userClearedRef = useRef(false);
  useEffect(() => {
    userClearedRef.current = false;
  }, [virtualNetworkId]);

  useEffect(() => {
    if (
      !virtualNetworkId ||
      isDisabled ||
      securityGroupListLoading ||
      securityGroupsError ||
      securityGroups.length !== 1 ||
      selectedSecurityGroups.length !== 0 ||
      userClearedRef.current
    ) {
      return;
    }
    const soleGroup = securityGroups[0];
    void setSecurityGroups(
      [{ id: soleGroup.id, name: soleGroup.metadata?.name ?? soleGroup.id }],
      true,
    );
  }, [
    isDisabled,
    securityGroupListLoading,
    securityGroups,
    securityGroupsError,
    selectedSecurityGroups.length,
    setSecurityGroups,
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
      {securityGroupListEmpty ? (
        <Alert variant="warning" isInline title={t('No ready security groups')}>
          <Content component="p">
            {t(
              'Create a security group for the selected virtual network first, then return to this step.',
            )}
          </Content>
        </Alert>
      ) : null}
      <FormGroup label={t('Security groups')} fieldId={name} isRequired>
        <MultiTypeaheadSelect
          id={name}
          initialOptions={sgMultiSelectOptions}
          placeholder={securityGroupListLoading ? t('Loading...') : t('Select security groups')}
          isDisabled={
            isDisabled || !virtualNetworkId || securityGroupListLoading || securityGroupListEmpty
          }
          noOptionsFoundMessage={(filter) => t('No options found for "{{filter}}"', { filter })}
          onSelectionChange={async (_event, selections) => {
            const newValues: ResourceSelectValue[] = (selections as string[]).map((id) => {
              const option = securityGroupOptions.find((group) => group.value === id);
              return { id, name: option?.label ?? id };
            });
            userClearedRef.current = newValues.length === 0;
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
            isDisabled:
              isDisabled || !virtualNetworkId || securityGroupListLoading || securityGroupListEmpty,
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
