import { Stack, StackItem, Title, useWizardContext } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import AddOnOperatorField from '@osac/ui-components/components/Form/AddOnOperatorField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import ProvisioningField from '@osac/ui-components/components/ProvisioningWizard/fields/ProvisioningField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { ClusterWizardValues } from './fields';

interface Props {
  serverError?: string;
  onSelectionChange: () => void;
}

const ClusterAddOnOperatorsStep = ({ serverError, onSelectionChange }: Props) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<ClusterWizardValues>();
  const { goToStepByIndex, steps } = useWizardContext();
  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Add-on operators')}
        </Title>
      </StackItem>
      <StackItem>
        <OsacForm>
          <ProvisioningField name="spec.addOnOperators">
            {({ valueName, isDisabled }) => (
              <AddOnOperatorField
                name={valueName}
                versionName={values.spec.versionName.value}
                readOnly={isDisabled}
                description={
                  isDisabled
                    ? t('These operators are locked by the catalog item.')
                    : t(
                        'Select the operators to install with this cluster. Dependencies are added automatically.',
                      )
                }
                serverError={serverError}
                onSelectionChange={onSelectionChange}
                orderMode
                onChangeVersion={
                  values.spec.versionName.locked
                    ? undefined
                    : () => {
                        const step = steps.find((candidate) => candidate.id === 'configuration');
                        if (step) {
                          goToStepByIndex(step.index);
                        }
                      }
                }
              />
            )}
          </ProvisioningField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default ClusterAddOnOperatorsStep;
