import { useFormikContext } from 'formik';

import ProjectField from '@osac/ui-components/components/Form/ProjectField';

import {
  CLUSTER_PULL_SECRET_FORM_PATH,
  CLUSTER_SSH_KEY_FORM_PATH,
  ClusterWizardValues,
} from './fields';
import PullSecretField from './fields/PullSecretField';
import NameField from '../../Form/NameField';
import OsacForm from '../../Form/OsacForm';
import SshPublicKeySecretField from '../../Form/SshPublicKeySecretField';
import { clearNetworkAttachmentSelections } from '../../ProvisioningWizard/fields/networkAttachments';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const ClusterGeneralStep = () => {
  const { values, setFieldValue } = useFormikContext<ClusterWizardValues>();

  return (
    <OsacForm>
      <ProjectField
        onSelect={(project) => {
          if (project === values.metadata.project) {
            return;
          }
          const networkAttachment = values.spec.networkAttachment;
          if (networkAttachment.locked && !networkAttachment.value.useDefaultNetwork) {
            void setFieldValue('metadata.project', values.metadata.project);
            return;
          }
          void setFieldValue(
            'spec.networkAttachment.value',
            clearNetworkAttachmentSelections(networkAttachment.value),
          );
          if (!values.spec.pullSecretSecret.locked) {
            void setFieldValue(`${CLUSTER_PULL_SECRET_FORM_PATH}.value`, '');
          }
          if (!values.spec.sshKey.locked) {
            void setFieldValue(`${CLUSTER_SSH_KEY_FORM_PATH}.value`, '');
          }
        }}
      />
      <NameField />
      <ProvisioningField name={CLUSTER_SSH_KEY_FORM_PATH}>
        {({ valueName, isDisabled }) => (
          <SshPublicKeySecretField
            name={valueName}
            project={values.metadata.project}
            isDisabled={isDisabled}
          />
        )}
      </ProvisioningField>
      <ProvisioningField name={CLUSTER_PULL_SECRET_FORM_PATH}>
        {({ valueName, isDisabled }) => (
          <PullSecretField
            name={valueName}
            project={values.metadata.project}
            isDisabled={isDisabled}
          />
        )}
      </ProvisioningField>
    </OsacForm>
  );
};

export default ClusterGeneralStep;
