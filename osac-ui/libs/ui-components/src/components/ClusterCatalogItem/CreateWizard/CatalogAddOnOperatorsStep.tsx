import { Stack, StackItem, Title } from '@patternfly/react-core';
import { useFormikContext } from 'formik';

import type { ClusterCatalogItemValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import CatalogField from '../../CatalogItem/CatalogField';
import CatalogFieldPolicyDescription from '../../CatalogItem/CatalogFieldPolicyDescription';
import AddOnOperatorField from '../../Form/AddOnOperatorField';
import OsacForm from '../../Form/OsacForm';

const CatalogAddOnOperatorsStep = () => {
  const { t } = useTranslation();
  const { values } = useFormikContext<ClusterCatalogItemValues>();
  const versionId = values.version.value.id;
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
      <StackItem>
        <OsacForm>
          <CatalogField name="addOnOperators">
            {({ valueName, labelInfo }) => (
              <AddOnOperatorField name={valueName} labelInfo={labelInfo} versionId={versionId} />
            )}
          </CatalogField>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default CatalogAddOnOperatorsStep;
