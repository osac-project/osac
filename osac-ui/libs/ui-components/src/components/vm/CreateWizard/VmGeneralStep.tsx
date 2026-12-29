import { useFormikContext } from 'formik';

import ProjectField from '@osac/ui-components/components/Form/ProjectField';

import {
  ComputeInstanceWizardValues,
  VM_SSH_KEY_FORM_PATH,
  VM_USER_DATA_FORM_PATH,
} from './fields';
import NameField from '../../Form/NameField';
import OsacForm from '../../Form/OsacForm';
import { clearNetworkAttachmentOnProjectChange } from '../../ProvisioningWizard/fields/networkAttachments';

const VmGeneralStep = () => {
  const { values, setFieldValue, setFieldTouched } =
    useFormikContext<ComputeInstanceWizardValues>();

  return (
    <OsacForm>
      <ProjectField
        onSelect={() => {
          if (!values.spec.userData.locked) {
            void setFieldValue(`${VM_USER_DATA_FORM_PATH}.value.secret`, '');
          }
          if (!values.spec.sshKey.locked) {
            void setFieldValue(`${VM_SSH_KEY_FORM_PATH}.value`, '');
          }
          clearNetworkAttachmentOnProjectChange(
            'spec.networking.networkAttachment',
            values.spec.networking.networkAttachment.locked,
            {
              setFieldValue,
              setFieldTouched,
            },
          );
        }}
      />
      <NameField />
    </OsacForm>
  );
};

export default VmGeneralStep;
