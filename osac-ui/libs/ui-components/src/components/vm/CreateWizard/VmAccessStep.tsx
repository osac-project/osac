import {
  Alert,
  AlertGroup,
  Button,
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

import { SecretType } from '@osac/types';

import {
  ComputeInstanceWizardValues,
  VM_SSH_KEY_FORM_PATH,
  VM_USER_DATA_FORM_PATH,
  getVmUserDataSecretType,
} from './fields';
import { useVmImageMetadata } from './useVmImageMetadata';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import OsacForm from '../../Form/OsacForm';
import SshPublicKeySecretField from '../../Form/SshPublicKeySecretField';
import UserDataField from '../../Form/UserDataField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const VmAccessStep = () => {
  const { t } = useTranslation();
  const formik = useFormikContext<ComputeInstanceWizardValues>();
  const { values } = formik;
  const {
    family,
    isSecretCleared,
    isSecretDisabled,
    isCheckingSecret,
    secretError,
    error,
    refetchImage,
  } = useVmImageMetadata(formik);
  const secretType = getVmUserDataSecretType(family);
  const isLinux = secretType === SecretType.USER_DATA;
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
          {isLinux && (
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
          {error ? (
            <Alert variant="danger" isInline title={t('Could not load disk images')}>
              <Stack hasGutter>
                <StackItem>{getErrorMessage(error)}</StackItem>
                <StackItem>
                  <Button variant="link" isInline onClick={() => void refetchImage()}>
                    {t('Retry')}
                  </Button>
                </StackItem>
              </Stack>
            </Alert>
          ) : null}
          <AlertGroup isLiveRegion>
            {secretError ? (
              <Alert variant="danger" isInline title={t('Could not check user-data compatibility')}>
                {getErrorMessage(secretError)}
              </Alert>
            ) : null}
            {isSecretCleared && (
              <Alert variant="warning" isInline title={t('User-data secret cleared')}>
                {t(
                  'The previously selected secret is incompatible with the selected disk image. Select a compatible secret or provide inline user data.',
                )}
              </Alert>
            )}
          </AlertGroup>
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
                  isCheckingSecret ? t('Checking user-data compatibility…') : undefined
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
