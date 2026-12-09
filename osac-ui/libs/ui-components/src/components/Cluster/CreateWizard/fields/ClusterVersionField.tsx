import { useMemo } from 'react';
import { Alert, Button, Stack, StackItem } from '@patternfly/react-core';
import { useField, useFormikContext } from 'formik';

import { ClusterVersions } from '@osac/types';

import { useListResource } from '../../../../api/use-resource';
import { CLUSTER_VERSION_ACTIVE_LIST_FILTER } from '../../../../api/v1/cluster-versions';
import { useTranslation } from '../../../../hooks/useTranslation';
import { getErrorMessage } from '../../../../utils/error';
import { SelectField } from '../../../Form/SelectField';
import type { ProvisioningFieldControlProps } from '../../../ProvisioningWizard/fields/provisioningFieldValue';
import type { ClusterWizardValues } from '../fields';
import { findVersionByName, isDeprecatedVersion, versionDisplayName } from '../versionUtils';

interface ClusterVersionFieldProps extends ProvisioningFieldControlProps {
  fieldId?: string;
  autoSelectSingleOption?: boolean;
}

const ClusterVersionField = ({
  name,
  fieldId = 'cluster-version',
  isDisabled = false,
  isRequired = true,
  labelInfo,
  autoSelectSingleOption = true,
}: ClusterVersionFieldProps) => {
  const { t } = useTranslation();
  const { setFieldValue, values } = useFormikContext<ClusterWizardValues>();
  const {
    data: versionReply,
    isLoading: versionsLoading,
    error: versionsError,
    refetch: refetchVersions,
  } = useListResource(ClusterVersions, { filter: CLUSTER_VERSION_ACTIVE_LIST_FILTER });
  const versions = versionReply?.items ?? [];

  const [versionField] = useField<string>(name);
  const [versionTenantField] = useField<string>('spec.versionTenant');
  const selectedTenant = versionTenantField.value || values.catalogItemReference?.tenant;
  const selectedVersion = findVersionByName(versions, versionField.value, selectedTenant);
  const isSelectedDeprecated = isDeprecatedVersion(selectedVersion);

  const versionOptions = useMemo(
    () =>
      (versionReply?.items ?? []).map((version) => {
        const versionName = version.metadata?.name ?? '';
        const duplicateName = (versionReply?.items ?? []).some(
          (other) => other.id !== version.id && other.metadata?.name === versionName,
        );
        const tenantLabel = duplicateName ? ` (${version.metadata?.tenant ?? ''})` : '';
        const label = `${versionDisplayName(version, versionName)}${tenantLabel}`;
        return {
          value: version.id,
          label: isDeprecatedVersion(version)
            ? t('{{version}} (deprecated)', { version: label })
            : label,
        };
      }),
    [versionReply, t],
  );

  return (
    <Stack hasGutter>
      {versionsError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Could not load cluster versions')}>
            <Stack hasGutter>
              <StackItem>{getErrorMessage(versionsError)}</StackItem>
              <StackItem>
                <Button variant="link" isInline onClick={() => void refetchVersions()}>
                  {t('Retry')}
                </Button>
              </StackItem>
            </Stack>
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <SelectField
          name={name}
          label={t('Version')}
          fieldId={fieldId}
          isRequired={isRequired}
          isDisabled={isDisabled}
          autoSelectSingleOption={autoSelectSingleOption}
          isLoading={versionsLoading}
          placeholder={t('Select a version')}
          options={versionOptions}
          selectedValue={selectedVersion?.id ?? ''}
          onSelect={(id) => {
            const selected = versions.find((version) => version.id === id);
            void setFieldValue(name, selected?.metadata?.name ?? '');
            void setFieldValue('spec.versionTenant', selected?.metadata?.tenant ?? '');
          }}
          labelInfo={labelInfo}
        />
        {isSelectedDeprecated ? (
          <Alert
            variant="warning"
            isInline
            title={t('This version is deprecated and may be removed in a future release.')}
          />
        ) : null}
      </StackItem>
    </Stack>
  );
};

export default ClusterVersionField;
