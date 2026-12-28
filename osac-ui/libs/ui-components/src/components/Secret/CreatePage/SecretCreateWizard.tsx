import { useCallback, useMemo, useState } from 'react';
import { useNavigate, useParams, useSearchParams } from 'react-router-dom';
import {
  Alert,
  Breadcrumb,
  BreadcrumbItem,
  Bullseye,
  Button,
  PageSection,
  PageSectionTypes,
  Spinner,
  Title,
  Wizard,
  WizardStep,
} from '@patternfly/react-core';
import { Formik } from 'formik';

import { Secrets as PublicSecrets, Secret } from '@osac/types';
import { Secrets as PrivateSecrets } from '@osac/types/private';
import {
  useCreateResource,
  useGetResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  buildPrivateSecretCreatePayload,
  buildPrivateSecretUpdatePayload,
  buildSecretCreatePayload,
  buildSecretUpdatePayload,
} from './payload';
import SecretDataStep from './steps/SecretDataStep';
import SecretGeneralStep from './steps/SecretGeneralStep';
import SecretReviewStep from './steps/SecretReviewStep';
import { getSecretValidationSchema, secretStepHasErrors } from './validation';
import { type SecretValues, getSecretValues } from './values';
import { useTranslation } from '../../../hooks/useTranslation';
import { FieldValidationProvider } from '../../Form/FieldValidationContext';
import LeaveFormConfirmation from '../../Form/LeaveFormConfirmation';
import { OSACWizardFooter } from '../../Wizard/OSACWizardFooter';
import { isTypeFilterValue, privateSecretToPublicSecret } from '../utils';

type SecretCreateWizardSteps = 'general' | 'data' | 'review';

interface SecretCreateWizardProps {
  secret?: Secret;
}

const SecretCreateWizard = ({ secret }: SecretCreateWizardProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const isAdmin = role === 'admin';
  const [searchParams] = useSearchParams();

  const typeParam = searchParams.get('type');

  const navigate = useNavigate();
  const {
    mutateAsync: createPublicAsync,
    error: createPublicError,
    reset: resetPublicCreate,
  } = useCreateResource(PublicSecrets);
  const {
    mutateAsync: updatePublicAsync,
    error: updatePublicError,
    reset: resetPublicUpdate,
  } = useUpdateResource(PublicSecrets);
  const {
    mutateAsync: createPrivateAsync,
    error: createPrivateError,
    reset: resetPrivateCreate,
  } = useCreateResource(PrivateSecrets);
  const {
    mutateAsync: updatePrivateAsync,
    error: updatePrivateError,
    reset: resetPrivateUpdate,
  } = useUpdateResource(PrivateSecrets);
  const [currentStep, setCurrentStep] = useState<SecretCreateWizardSteps>('general');

  const handleErrorReset = useCallback(() => {
    resetPublicCreate();
    resetPublicUpdate();
    resetPrivateCreate();
    resetPrivateUpdate();
  }, [resetPrivateCreate, resetPrivateUpdate, resetPublicCreate, resetPublicUpdate]);

  const initialValues = useMemo(
    () => getSecretValues(typeParam && isTypeFilterValue(typeParam) ? typeParam : null, secret),
    // only on initial render
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [],
  );

  const onSubmit = async (values: SecretValues) => {
    try {
      if (secret) {
        if (isAdmin) {
          await updatePrivateAsync({
            object: {
              id: secret.id,
              ...buildPrivateSecretUpdatePayload(values),
            },
          });
        } else {
          await updatePublicAsync({
            object: {
              id: secret.id,
              ...buildSecretUpdatePayload(values),
            },
          });
        }
        navigate(`/secrets/${secret.id}`);
      } else {
        if (isAdmin) {
          const resp = await createPrivateAsync({
            object: buildPrivateSecretCreatePayload(values),
          });
          navigate(resp.object?.id ? `/secrets/${resp.object.id}` : '/secrets');
        } else {
          const resp = await createPublicAsync({ object: buildSecretCreatePayload(values) });
          navigate(resp.object?.id ? `/secrets/${resp.object.id}` : '/secrets');
        }
      }
    } catch {
      // nothing to do, tanstack handles the error
    }
  };

  return (
    <Formik<SecretValues>
      initialValues={initialValues}
      validationSchema={getSecretValidationSchema(t, !!secret, isAdmin)}
      onSubmit={onSubmit}
    >
      <>
        <PageSection hasBodyWrapper={false}>
          <Breadcrumb>
            <BreadcrumbItem>
              <Button variant="link" isInline onClick={() => navigate('/secrets')}>
                {t('Secrets')}
              </Button>
            </BreadcrumbItem>
            {secret && (
              <BreadcrumbItem>
                <Button variant="link" isInline onClick={() => navigate(`/secrets/${secret.id}`)}>
                  {secret.metadata?.name}
                </Button>
              </BreadcrumbItem>
            )}
            <BreadcrumbItem isActive>
              {secret ? t('Edit secret') : t('Create secret')}
            </BreadcrumbItem>
          </Breadcrumb>
          <Title headingLevel="h1" size="3xl">
            {secret ? t('Edit secret') : t('Create secret')}
          </Title>
        </PageSection>
        <FieldValidationProvider>
          <LeaveFormConfirmation />
          <PageSection
            hasBodyWrapper={false}
            type={PageSectionTypes.wizard}
            aria-label={t('Secret create wizard')}
          >
            <Wizard
              navAriaLabel={t('Create Secret steps')}
              isVisitRequired
              footer={
                <OSACWizardFooter
                  onCancel={() => navigate('/secrets')}
                  stepHasErrors={secretStepHasErrors}
                  isEdit={!!secret}
                  error={
                    isAdmin
                      ? createPrivateError || updatePrivateError
                      : createPublicError || updatePublicError
                  }
                  onErrorReset={handleErrorReset}
                />
              }
              onStepChange={(_, step) => {
                setCurrentStep(step.id as SecretCreateWizardSteps);
              }}
            >
              <WizardStep id="general" name={t('General')}>
                {currentStep === 'general' && <SecretGeneralStep isEdit={!!secret} />}
              </WizardStep>
              <WizardStep id="data" name={t('Secret data')}>
                {currentStep === 'data' && <SecretDataStep isEdit={!!secret} />}
              </WizardStep>
              <WizardStep id="review" name={t('Review')}>
                {currentStep === 'review' && <SecretReviewStep />}
              </WizardStep>
            </Wizard>
          </PageSection>
        </FieldValidationProvider>
      </>
    </Formik>
  );
};

const SecretCreatePage = () => {
  const { t } = useTranslation();
  const { id } = useParams<{ id: string }>();
  const { role } = useSession();
  const publicSecretQuery = useGetResource(
    PublicSecrets,
    { id: id ?? '' },
    { enabled: Boolean(id) && role !== 'admin' },
  );
  const privateSecretQuery = useGetResource(
    PrivateSecrets,
    { id: id ?? '' },
    { enabled: Boolean(id) && role === 'admin' },
  );
  const isLoading = role === 'admin' ? privateSecretQuery.isLoading : publicSecretQuery.isLoading;
  const error = role === 'admin' ? privateSecretQuery.error : publicSecretQuery.error;
  const secret =
    role === 'admin'
      ? privateSecretQuery.data?.object
        ? privateSecretToPublicSecret(privateSecretQuery.data.object)
        : undefined
      : publicSecretQuery.data?.object;

  if (isLoading) {
    return (
      <Bullseye>
        <Spinner />
      </Bullseye>
    );
  }

  if (error) {
    return (
      <Alert variant="danger" isInline title={t('Failed to fetch secret')}>
        {getErrorMessage(error)}
      </Alert>
    );
  }

  return <SecretCreateWizard secret={secret} />;
};

export default SecretCreatePage;
