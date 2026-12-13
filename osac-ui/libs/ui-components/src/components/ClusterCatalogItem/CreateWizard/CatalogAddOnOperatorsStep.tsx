import { Alert, Button, Stack, StackItem, Title } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import { ClusterVersions } from '@osac/types';

import type { ClusterCatalogItemValues } from './values';
import { useGetResource } from '../../../api/use-resource';
import { useTranslation } from '../../../hooks/useTranslation';
import { getErrorMessage } from '../../../utils/error';
import CatalogField from '../../CatalogItem/CatalogField';
import CatalogFieldPolicyDescription from '../../CatalogItem/CatalogFieldPolicyDescription';
import AddOnOperatorField from '../../Form/AddOnOperatorField';
import OsacForm from '../../Form/OsacForm';

const CatalogAddOnOperatorsStep = () => {
  const { t } = useTranslation();
  const { values } = useFormikContext<ClusterCatalogItemValues>();
  const versionId = values.version.value.id;
  const { data, isError, error, refetch } = useGetResource(
    ClusterVersions,
    { id: versionId },
    { enabled: Boolean(versionId) },
  );
  const version = isError ? undefined : data?.object?.spec?.version;

  return (
    <Stack hasGutter>
      <StackItem>
        <Title headingLevel="h2" size="lg">
          {t('Add-on operators')}
        </Title>
      </StackItem>
      <StackItem>
        <CatalogFieldPolicyDescription
          description={t(
            'Configure the whole operator list for clusters created from this catalog item.',
          )}
        />
      </StackItem>
      {isError ? (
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
          <CatalogField name="addOnOperators">
            {({ valueName, labelInfo }) => (
              <AddOnOperatorField name={valueName} labelInfo={labelInfo} version={version} />
            )}
          </CatalogField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default CatalogAddOnOperatorsStep;
