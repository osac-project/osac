import type { ReactNode } from 'react';
import {
  Alert,
  Content,
  Divider,
  Flex,
  FlexItem,
  Label,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { GuestOSFamily, SecretType } from '@osac/types';

import {
  ComputeInstanceWizardValues,
  VM_SSH_KEY_FORM_PATH,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';
import VmUserDataWarning from './VmUserDataWarning';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import OsacForm from '../../Form/OsacForm';
import SshPublicKeySecretField from '../../Form/SshPublicKeySecretField';
import UserDataField from '../../Form/UserDataField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

interface Props {
  isSecretCleared?: boolean;
  isCheckingSecret?: boolean;
  secretError?: unknown;
  imageError?: ReactNode;
}

const VmAccessStep = ({
  isSecretCleared = false,
  isCheckingSecret = false,
  secretError,
  imageError,
}: Props) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<ComputeInstanceWizardValues>();
  const family = values.spec.guestOsFamily;
  const isSecretDisabled = family === undefined || isCheckingSecret;
  const secretType = getVmUserDataSecretType(family);
  const isLinux = secretType === SecretType.USER_DATA;
  const showSshKey =
    values.spec.guestOsFamily === GuestOSFamily.GUEST_OS_FAMILY_LINUX ||
    values.spec.guestOsFamily === GuestOSFamily.GUEST_OS_FAMILY_UNSPECIFIED;
  const userDataLabel = isLinux ? t('Cloud-init') : t('Sysprep');
  const userDataDescription = isLinux
    ? t('User data applied when the virtual machine starts.')
    : t('Supply an Unattend.xml for first-boot customization.');
  const headerDescription = isLinux
    ? t('Configure access and the first-boot initialization for this virtual machine.')
    : t('Configure first-boot customization for this Windows virtual machine.');

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Access & Initial run')}
        </Title>
      </StackItem>
      <StackItem>
        <Content component="p">{headerDescription}</Content>
      </StackItem>
      <StackItem>
        <OsacForm>
          {showSshKey && (
            <ProvisioningField name={VM_SSH_KEY_FORM_PATH}>
              {({ valueName, isDisabled }) => (
                <SshPublicKeySecretField
                  name={valueName}
                  project={values.metadata.project}
                  isDisabled={isDisabled}
                  placeholder={t('Select an SSH public key')}
                />
              )}
            </ProvisioningField>
          )}
          <Divider />
          <Flex
            alignItems={{ default: 'alignItemsCenter' }}
            spaceItems={{ default: 'spaceItemsSm' }}
          >
            <FlexItem>
              <Title headingLevel="h3" size="md">
                {userDataLabel}
              </Title>
            </FlexItem>
            {!isLinux && (
              <FlexItem>
                <Label color="grey" variant="outline" isCompact>
                  {t('Windows only')}
                </Label>
              </FlexItem>
            )}
          </Flex>
          <div>{userDataDescription}</div>
          {imageError}
          {secretError ? (
            <Alert variant="danger" isInline title={t('Failed to fetch secrets')}>
              {getErrorMessage(secretError)}
            </Alert>
          ) : null}
          <VmUserDataWarning isSecretCleared={isSecretCleared} />
          <ProvisioningField name={VM_USER_DATA_FORM_PATH}>
            {({ valueName, isDisabled }) => (
              <UserDataField
                label=""
                inlinePlaceholder={
                  isLinux ? t('Add cloud-init configuration') : t('Paste Unattend.xml content')
                }
                name={valueName}
                projectName={values.metadata.project}
                secretType={secretType}
                isDisabled={isDisabled}
                isSecretDisabled={isSecretDisabled}
                secretHelperText={
                  isCheckingSecret
                    ? t('Checking user-data compatibility…')
                    : family === undefined && !imageError
                      ? t('Checking disk image…')
                      : undefined
                }
              />
            )}
          </ProvisioningField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default VmAccessStep;
