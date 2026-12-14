import { Card, CardBody, CardTitle } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import ProjectField from '@osac/ui-components/components/Form/ProjectField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ClusterOperatorSummary from './ClusterOperatorSummary';
import {
  CLUSTER_PULL_SECRET_FORM_PATH,
  CLUSTER_SSH_KEY_FORM_PATH,
  ClusterWizardValues,
} from './fields';
import PullSecretField from './fields/PullSecretField';
import NameField from '../../Form/NameField';
import OsacForm from '../../Form/OsacForm';
import SshPublicKeySecretField from '../../Form/SshPublicKeySecretField';
import ProvisioningField from '../../ProvisioningWizard/fields/ProvisioningField';

const ClusterGeneralStep = () => {
  const { t } = useTranslation();
  const { values, setFieldValue } = useFormikContext<ClusterWizardValues>();

  return (
    <OsacForm>
      <Card isCompact>
        <CardTitle>{t('Add-on operators')}</CardTitle>
        <CardBody>
          {values.spec.addOnOperators.value.length ? (
            <ClusterOperatorSummary references={values.spec.addOnOperators.value} />
          ) : values.spec.addOnOperators.locked ? (
            t('No operators included')
          ) : (
            t('Select at launch')
          )}
        </CardBody>
      </Card>
      <ProjectField
        onSelect={() => {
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
