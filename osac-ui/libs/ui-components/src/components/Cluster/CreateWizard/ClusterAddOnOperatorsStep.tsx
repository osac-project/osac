import { Alert, Button, Stack, StackItem, Title, useWizardContext } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { ClusterVersions } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { CLUSTER_VERSION_ACTIVE_LIST_FILTER } from '@osac/ui-components/api/v1/cluster-versions';
import AddOnOperatorField from '@osac/ui-components/components/Form/AddOnOperatorField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import type { ClusterWizardValues } from './fields';
import { findVersionByName } from './versionUtils';

interface Props {
  serverError?: string;
  onSelectionChange: () => void;
}

const ClusterAddOnOperatorsStep = ({ serverError, onSelectionChange }: Props) => {
  const { t } = useTranslation();
  const { values } = useFormikContext<ClusterWizardValues>();
  const { goToStepByIndex, steps } = useWizardContext();
  const locked = values.spec.addOnOperators.locked;
  const versionName = values.spec.versionName.value;
  const { data, error, refetch } = useListResource(
    ClusterVersions,
    { filter: CLUSTER_VERSION_ACTIVE_LIST_FILTER },
    { enabled: Boolean(versionName) },
  );
  const version = findVersionByName(data?.items ?? [], versionName)?.spec?.version;

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Add-on operators')}
        </Title>
      </StackItem>
      {error ? (
        <StackItem>
          <Alert variant="warning" isInline title={t('Could not load cluster version details')}>
            {getErrorMessage(error)}{' '}
            <Button variant="link" isInline onClick={() => void refetch()}>
              {t('Retry')}
            </Button>
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <OsacForm>
          <AddOnOperatorField
            name="spec.addOnOperators.value"
            version={version}
            readOnly={locked}
            description={
              locked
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
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default ClusterAddOnOperatorsStep;
