import { ActionGroup, Alert, Button, FormGroup } from '@patternfly/react-core';
import { Formik, type FormikProps } from 'formik';

import { type ExternalIP, ExternalIPs } from '@osac/types';
import { useCreateResource } from '@osac/ui-components/api/use-resource';

import { buildExternalIpCreatePayload } from './CreatePage/payload';
import { getExternalIpSchema } from './CreatePage/validation';
import type { ExternalIpFormValues } from './CreatePage/values';
import ExternalIpPoolSelectField from './ExternalIpPoolSelectField';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { FieldValidationProvider, useFieldValidation } from '../Form/FieldValidationContext';
import LeaveFormConfirmation from '../Form/LeaveFormConfirmation';
import NameField from '../Form/NameField';
import OsacForm from '../Form/OsacForm';
import ProjectField from '../Form/ProjectField';

export interface ExternalIpCreateFormProps {
  /**
   * Fixed project of the selected network, rendered read-only in the inline
   * modal. When omitted the Project field stays editable, as on the page.
   */
  project?: string;
  initialValues: ExternalIpFormValues;
  /** DOM id of the pool field; the page and modal render in different trees. */
  poolFieldId: string;
  /** Warn before leaving with unsaved changes; only the page can confirm-leave. */
  confirmLeave?: boolean;
  onCreated: (externalIp: ExternalIP) => void;
  onCancel: () => void;
}

/**
 * The inline modal's fixed project, shown as plain text: no input control,
 * no required marker. The tenant root project displays as "Root", matching
 * the project pickers.
 */
const ReadOnlyProjectField = ({ project }: { project: string }) => {
  const { t } = useTranslation();

  return (
    <FormGroup label={t('Project')} fieldId="metadata.project">
      <span>{project || t('Root')}</span>
    </FormGroup>
  );
};

interface ExternalIpCreateFormBodyProps {
  formik: FormikProps<ExternalIpFormValues>;
  error: Error | null;
  /** Fixed project of the inline modal; empty shows the tenant default. */
  project?: string;
  poolFieldId: string;
  confirmLeave?: boolean;
  onCancel: () => void;
}

const ExternalIpCreateFormBody = ({
  formik,
  error,
  project,
  poolFieldId,
  confirmLeave,
  onCancel,
}: ExternalIpCreateFormBodyProps) => {
  const { t } = useTranslation();
  const { setShowErrors } = useFieldValidation();

  return (
    <OsacForm>
      {confirmLeave ? <LeaveFormConfirmation /> : null}
      {project !== undefined ? <ReadOnlyProjectField project={project} /> : <ProjectField />}
      <NameField />
      <ExternalIpPoolSelectField name="pool" fieldId={poolFieldId} />
      {error ? (
        <Alert variant="danger" title={t('Failed to create external IP')} isInline>
          {getErrorMessage(error)}
        </Alert>
      ) : null}
      <ActionGroup>
        <Button
          variant="primary"
          isLoading={formik.isSubmitting}
          isDisabled={formik.isSubmitting}
          onClick={() => {
            setShowErrors(true);
            formik.handleSubmit();
          }}
        >
          {t('Create external IP')}
        </Button>
        <Button variant="link" isDisabled={formik.isSubmitting} onClick={onCancel}>
          {t('Cancel')}
        </Button>
      </ActionGroup>
    </OsacForm>
  );
};

/**
 * The External IP create form shared by the create page and the inline modal
 * over the NAT gateway form: Project, Name and IP pool fields plus the
 * create/cancel actions, the shared validation and the create payload.
 */
const ExternalIpCreateForm = ({
  project,
  initialValues,
  poolFieldId,
  confirmLeave,
  onCreated,
  onCancel,
}: ExternalIpCreateFormProps) => {
  const { t } = useTranslation();
  const { mutateAsync: createExternalIp, error } = useCreateResource(ExternalIPs);

  return (
    <FieldValidationProvider>
      <Formik<ExternalIpFormValues>
        initialValues={initialValues}
        validationSchema={getExternalIpSchema(t)}
        onSubmit={async (values, formik) => {
          try {
            const payload =
              project !== undefined
                ? buildExternalIpCreatePayload({
                    ...values,
                    metadata: { ...values.metadata, project },
                  })
                : buildExternalIpCreatePayload(values);
            const response = await createExternalIp({ object: payload });
            if (response.object) {
              onCreated(response.object);
            } else {
              formik.setSubmitting(false);
            }
          } catch {
            // The mutation's error is rendered above; keep the entered values.
            formik.setSubmitting(false);
          }
        }}
      >
        {(formik) => (
          <ExternalIpCreateFormBody
            formik={formik}
            error={error}
            project={project}
            poolFieldId={poolFieldId}
            confirmLeave={confirmLeave}
            onCancel={onCancel}
          />
        )}
      </Formik>
    </FieldValidationProvider>
  );
};

export default ExternalIpCreateForm;
