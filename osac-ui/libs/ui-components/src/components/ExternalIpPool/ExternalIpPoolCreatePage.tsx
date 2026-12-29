import { useNavigate } from 'react-router-dom';
import {
  ActionList,
  ActionListGroup,
  ActionListItem,
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Button,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';

import { ExternalIPPools } from '@osac/types/private';
import { useCreateResource } from '@osac/ui-components/api/use-resource';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import NameField from '@osac/ui-components/components/Form/NameField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { toCreateRequest } from './payload';
import { getExternalIpPoolSchema } from './validation';
import {
  EXTERNAL_IP_POOLS_LIST_PATH,
  type ExternalIpPoolFormValues,
  externalIpPoolDetailsPath,
  getExternalIpPoolValues,
} from './values';

export const ExternalIpPoolCreatePage = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { mutateAsync: createPool, error } = useCreateResource(ExternalIPPools);

  const onSubmit = async (values: ExternalIpPoolFormValues) => {
    try {
      const response = await createPool(toCreateRequest(values));
      const id = response.object?.id;
      navigate(id ? externalIpPoolDetailsPath(id) : EXTERNAL_IP_POOLS_LIST_PATH);
    } catch {
      // The mutation error is rendered below the form; keep the values.
    }
  };

  return (
    <ListPage
      title={t('Create external IP pool')}
      breadcrumb={
        <Breadcrumb>
          <BreadcrumbItem>
            <Button variant="link" isInline onClick={() => navigate(EXTERNAL_IP_POOLS_LIST_PATH)}>
              {t('External IP pools')}
            </Button>
          </BreadcrumbItem>
          <BreadcrumbItem isActive>{t('Create')}</BreadcrumbItem>
        </Breadcrumb>
      }
    >
      <Formik<ExternalIpPoolFormValues>
        initialValues={getExternalIpPoolValues()}
        validationSchema={getExternalIpPoolSchema(t)}
        onSubmit={onSubmit}
      >
        {({ submitForm, isSubmitting, isValid }) => (
          <Stack hasGutter>
            <StackItem>
              <OsacForm>
                <NameField />
                <TextField
                  name="cidrs.0"
                  label={t('IPv4 CIDR')}
                  fieldId="external-ip-pool-cidr-0"
                  placeholder="10.128.0.0/14"
                  isRequired
                />
              </OsacForm>
            </StackItem>

            {!!error && (
              <StackItem>
                <Alert variant="danger" isInline title={t('Failed to create external IP pool')}>
                  {getErrorMessage(error)}
                </Alert>
              </StackItem>
            )}

            <StackItem>
              <ActionList>
                <ActionListGroup>
                  <ActionListItem>
                    <Button
                      variant="primary"
                      onClick={() => void submitForm()}
                      isDisabled={isSubmitting || !isValid}
                      isLoading={isSubmitting}
                    >
                      {t('Create')}
                    </Button>
                  </ActionListItem>
                  <ActionListItem>
                    <Button
                      variant="link"
                      onClick={() => navigate(EXTERNAL_IP_POOLS_LIST_PATH)}
                      isDisabled={isSubmitting}
                    >
                      {t('Cancel')}
                    </Button>
                  </ActionListItem>
                </ActionListGroup>
              </ActionList>
            </StackItem>
          </Stack>
        )}
      </Formik>
    </ListPage>
  );
};

export default ExternalIpPoolCreatePage;
