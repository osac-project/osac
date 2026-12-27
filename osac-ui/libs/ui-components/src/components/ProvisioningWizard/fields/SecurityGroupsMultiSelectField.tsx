import { useMemo } from 'react';
import { Alert, Button, Content, FormGroup } from '@patternfly/react-core';
import { MultiTypeaheadSelect, type MultiTypeaheadSelectOption } from '@patternfly/react-templates';
import { useField } from 'formik';

import { SecurityGroups } from '@osac/types';

import type { ProvisioningFieldControlProps } from './provisioningFieldValue';
import { useSecurityGroupSelection } from './useSecurityGroupSelection';
import { useListResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { getVisibleFieldError } from '../../Form/fieldError';
import { useShowFieldValidationErrors } from '../../Form/FieldValidationContext';
import { FormFieldHelper } from '../../Form/FormFieldHelper';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { securityGroupFilterForVirtualNetworkList } from '../../networking/networking';

interface SecurityGroupsMultiSelectFieldProps extends ProvisioningFieldControlProps {
  virtualNetworkName: string;
  isRequired?: boolean;
}

const SecurityGroupsMultiSelectField = ({
  name,
  virtualNetworkName,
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
  const selectedSecurityGroups = useMemo(() => sgField.value ?? [], [sgField.value]);
  const securityGroupListLoading =
    Boolean(virtualNetworkId) && (securityGroupsLoading || securityGroupsFetching);
  const securityGroupListEmpty =
    Boolean(virtualNetworkId) &&
    !securityGroupsLoading &&
    !securityGroupsFetching &&
    !securityGroupsError &&
    Boolean(securityGroupsData) &&
    securityGroups.length === 0;
  const selectionScope = virtualNetworkId;
  useSecurityGroupSelection({
    scope: selectionScope,
    securityGroups,
    selectedSecurityGroups,
    isDisabled,
    isLoading: securityGroupsLoading || securityGroupsFetching,
    hasError: Boolean(securityGroupsError),
    hasData: Boolean(securityGroupsData),
    setValue: sgHelpers.setValue,
  });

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
      <FormGroup label={t('Security groups')} fieldId={name} isRequired={isRequired}>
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
