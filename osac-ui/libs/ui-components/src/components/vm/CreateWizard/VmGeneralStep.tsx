import { useFormikContext } from 'formik';

import ProjectField from '@osac/ui-components/components/Form/ProjectField';

import {
  ComputeInstanceWizardValues,
  VM_NETWORK_ATTACHMENT_FORM_PATH,
  VM_SSH_KEY_FORM_PATH,
  VM_USER_DATA_FORM_PATH,
} from './fields';
import NameField from '../../Form/NameField';
import OsacForm from '../../Form/OsacForm';
import { clearNetworkAttachmentSelections } from '../../ProvisioningWizard/fields/networkAttachments';

const VmGeneralStep = () => {
  const { values, setFieldValue } = useFormikContext<ComputeInstanceWizardValues>();

  return (
    <OsacForm>
      <ProjectField
        onSelect={(project) => {
          if (project === values.metadata.project) {
            return;
          }
          const networkAttachment = values.spec.networking.networkAttachment;
          if (networkAttachment.locked && !networkAttachment.value.useDefaultNetwork) {
            void setFieldValue('metadata.project', values.metadata.project);
            return;
          }
          void setFieldValue(
            `${VM_NETWORK_ATTACHMENT_FORM_PATH}.value`,
            clearNetworkAttachmentSelections(networkAttachment.value),
          );
          if (!values.spec.userData.locked) {
            void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '');
          }
          if (!values.spec.sshKey.locked) {
            void setFieldValue(`${VM_SSH_KEY_FORM_PATH}.value`, '');
          }
        }}
      />
      <NameField />
    </OsacForm>
  );
};

export default VmGeneralStep;
