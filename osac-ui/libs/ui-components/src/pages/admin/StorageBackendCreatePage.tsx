import { useNavigate, useParams } from 'react-router-dom';
import {
  ActionList,
  ActionListGroup,
  ActionListItem,
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Bullseye,
  Button,
  PageSection,
  Spinner,
  Stack,
  StackItem,
  Title,
} from '@patternfly/react-core';
import { Formik } from 'formik';
import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import { type StorageBackend, StorageBackends } from '@osac/types/private';
import {
  useCreateResource,
  useGetResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import LeaveFormConfirmation from '@osac/ui-components/components/Form/LeaveFormConfirmation';
import NameField from '@osac/ui-components/components/Form/NameField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import {
  SelectField,
  type SelectFieldOption,
} from '@osac/ui-components/components/Form/SelectField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import {
  CSP_MANAGED_PROVIDER,
  getStorageBackendProviderLabel,
  selectableStorageBackendProviders,
} from '@osac/ui-components/utils/storageBackendProvider';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

const BACKENDS_LIST_PATH = '/admin/infrastructure/storage/backends';

interface StorageBackendFormValues {
  metadata: { name: string };
  provider: string;
  endpoint: string;
  description: string;
  credentials: { username: string; password: string };
}

const getInitialValues = (backend?: StorageBackend): StorageBackendFormValues => ({
  metadata: { name: backend?.metadata?.name ?? '' },
  provider: backend?.spec?.provider ?? '',
  endpoint: backend?.spec?.endpoint ?? '',
  description: backend?.spec?.description ?? '',
  credentials: { username: '', password: '' },
});

const getStorageBackendSchema = (t: TFunction, isEdit: boolean) => {
  const pairError = t('Enter both username and password, or leave both blank');
  const pairedCredentials = Yup.object({
    username: Yup.string().test('credentials-pair', pairError, function (value) {
      const parent = this.parent as { username?: string; password?: string } | undefined;
      return !!value === !!parent?.password;
    }),
    password: Yup.string().test('credentials-pair', pairError, function (value) {
      const parent = this.parent as { username?: string; password?: string } | undefined;
      return !!value === !!parent?.username;
    }),
  });
  return Yup.object({
    metadata: Yup.object({ name: resourceNameSchema(t) }),
    provider: Yup.string().required(t('Provider is required')),
    endpoint: Yup.string().when('provider', {
      is: CSP_MANAGED_PROVIDER,
      otherwise: (schema) => schema.required(t('Endpoint is required')),
    }),
    description: Yup.string(),
    // On edit, both blank keeps the credentials unchanged.
    credentials: Yup.object().when('provider', {
      is: CSP_MANAGED_PROVIDER,
      otherwise: () =>
        isEdit
          ? pairedCredentials
          : Yup.object({
              username: Yup.string().required(t('Username is required')),
              password: Yup.string().required(t('Password is required')),
            }),
    }),
  });
};

const StorageBackendForm = ({ backend }: { backend?: StorageBackend }) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const isEdit = !!backend;
  const { mutateAsync: create, error: createError } = useCreateResource(StorageBackends);
  const { mutateAsync: update, error: updateError } = useUpdateResource(StorageBackends);
  const error = isEdit ? updateError : createError;

  const providerOptions: SelectFieldOption[] = selectableStorageBackendProviders
    .filter(({ key }) => key !== 'netapp')
    .map(({ key }) => ({ value: key, label: getStorageBackendProviderLabel(key, t) }));
  // The pinned options lack this provider until the authorized API pin update.
  providerOptions.push({
    value: CSP_MANAGED_PROVIDER,
    label: getStorageBackendProviderLabel(CSP_MANAGED_PROVIDER, t),
  });
  const currentProvider = backend?.spec?.provider;
  if (currentProvider && !providerOptions.some(({ value }) => value === currentProvider)) {
    providerOptions.push({ value: currentProvider, label: currentProvider });
  }

  const onSubmit = async (values: StorageBackendFormValues) => {
    const spec = {
      description: values.description,
      ...(values.provider !== CSP_MANAGED_PROVIDER && {
        endpoint: values.endpoint,
        ...(values.credentials.username &&
          values.credentials.password && { credentials: values.credentials }),
      }),
    };
    try {
      if (backend) {
        await update({
          object: {
            id: backend.id,
            spec,
          },
        });
        navigate(BACKENDS_LIST_PATH);
      } else {
        const created = await create({
          object: {
            metadata: values.metadata,
            spec: {
              ...spec,
              provider: values.provider,
              // The pinned binding's implicit false is omitted from Connect JSON.
              cspManaged: false,
            },
          },
        });
        navigate(`${BACKENDS_LIST_PATH}/${created.object?.id}`);
      }
    } catch {
      // Surfaced via the mutation's own `error` state below; nothing further to do here.
    }
  };

  return (
    <>
      <PageSection hasBodyWrapper={false}>
        <Stack hasGutter>
          <Breadcrumb>
            <BreadcrumbItem>
              <Button variant="link" isInline onClick={() => navigate(BACKENDS_LIST_PATH)}>
                {t('Storage Backends')}
              </Button>
            </BreadcrumbItem>
            <BreadcrumbItem isActive>{isEdit ? t('Edit') : t('Create')}</BreadcrumbItem>
          </Breadcrumb>
          <Title headingLevel="h1" size="3xl">
            {isEdit ? t('Edit storage backend') : t('Create storage backend')}
          </Title>
        </Stack>
      </PageSection>
      <PageSection hasBodyWrapper={false}>
        <Formik
          initialValues={getInitialValues(backend)}
          validationSchema={getStorageBackendSchema(t, isEdit)}
          onSubmit={onSubmit}
        >
          {({ submitForm, isSubmitting, values }) => (
            <Stack hasGutter>
              <LeaveFormConfirmation />
              <StackItem>
                <OsacForm>
                  <NameField isDisabled={isEdit} />
                  <SelectField
                    name="provider"
                    label={t('Provider')}
                    fieldId="storage-backend-provider"
                    isRequired
                    isDisabled={isEdit}
                    options={providerOptions}
                  />
                  {values.provider !== CSP_MANAGED_PROVIDER && (
                    <TextField
                      name="endpoint"
                      label={t('Endpoint')}
                      fieldId="storage-backend-endpoint"
                      isRequired
                    />
                  )}
                  <TextField
                    name="description"
                    label={t('Description')}
                    fieldId="storage-backend-description"
                  />
                  {values.provider !== CSP_MANAGED_PROVIDER && (
                    <>
                      <TextField
                        name="credentials.username"
                        label={t('Username')}
                        fieldId="storage-backend-username"
                        isRequired={!isEdit}
                        helperText={
                          isEdit ? t('Leave blank to keep the current credentials.') : undefined
                        }
                      />
                      <TextField
                        name="credentials.password"
                        label={t('Password')}
                        fieldId="storage-backend-password"
                        type="password"
                        isRequired={!isEdit}
                      />
                    </>
                  )}
                </OsacForm>
              </StackItem>

              {!!error && (
                <StackItem>
                  <Alert
                    variant="danger"
                    title={
                      isEdit
                        ? t('Failed to update storage backend')
                        : t('Failed to create storage backend')
                    }
                    isInline
                  >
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
                        onClick={submitForm}
                        isDisabled={isSubmitting}
                        isLoading={isSubmitting}
                      >
                        {isEdit ? t('Save') : t('Create')}
                      </Button>
                    </ActionListItem>
                    <ActionListItem>
                      <Button
                        variant="link"
                        onClick={() => navigate(BACKENDS_LIST_PATH)}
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
      </PageSection>
    </>
  );
};

export const StorageBackendCreatePage = () => {
  const { t } = useTranslation();
  const { id } = useParams<{ id: string }>();
  const { data, isLoading, error } = useGetResource(
    StorageBackends,
    { id: id ?? '' },
    { enabled: !!id },
  );

  if (id) {
    if (isLoading) {
      return (
        <Bullseye>
          <Spinner />
        </Bullseye>
      );
    }

    if (error) {
      return (
        <Alert variant="danger" isInline title={t('Failed to fetch storage backend')}>
          {getErrorMessage(error)}
        </Alert>
      );
    }
  }

  return <StorageBackendForm backend={data?.object} />;
};
