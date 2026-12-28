import { useState } from 'react';
import {
  Alert,
  FormGroup,
  MenuToggle,
  Select,
  SelectList,
  SelectOption,
} from '@patternfly/react-core';
import { useField, useFormikContext } from 'formik';

import {
  type Project as PrivateProject,
  Projects as PrivateProjects,
  Tenants as PrivateTenants,
} from '@osac/types/private';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import { getVisibleFieldError } from '@osac/ui-components/components/Form/fieldError';
import { useShowFieldValidationErrors } from '@osac/ui-components/components/Form/FieldValidationContext';
import { FormFieldHelper } from '@osac/ui-components/components/Form/FormFieldHelper';
import {
  ResourceSelectField,
  type ResourceSelectValue,
  emptyResourceSelectValue,
} from '@osac/ui-components/components/Form/ResourceSelectField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import { ROOT_SECRET_PROJECT_ID, type SecretValues } from './values';

interface SecretTargetScopeFieldsProps {
  isEdit: boolean;
}

const PROJECT_FIELD_ID = 'secret-target-project';

const SecretTargetScopeFields = ({ isEdit }: SecretTargetScopeFieldsProps) => {
  const { t } = useTranslation();
  const { setFieldValue, values } = useFormikContext<SecretValues>();
  const [projectField, projectMeta, projectHelpers] =
    useField<ResourceSelectValue>('targetProject');
  const showValidationErrors = useShowFieldValidationErrors();
  const projectError = getVisibleFieldError(projectMeta, showValidationErrors);
  const [isProjectOpen, setIsProjectOpen] = useState(false);
  const selectedTenant = values.targetTenant;
  const projectFilter = selectedTenant.id
    ? cel<PrivateProject>((builder) => builder.field('metadata.tenant').equals(selectedTenant.id))
    : undefined;
  const {
    data: projectResponse,
    isLoading: projectsLoading,
    error: projectsError,
  } = useListAllResources(PrivateProjects, projectFilter, {
    enabled: Boolean(selectedTenant.id),
  });
  const projects = (projectResponse?.items ?? []).filter(
    (project) =>
      project.metadata?.tenant === selectedTenant.id &&
      (project.metadata?.name === 'system' ||
        (isEdit && project.metadata?.name === values.metadata.project)),
  );
  const showRootProject =
    (isEdit && values.metadata.project === '') || projectField.value.id === ROOT_SECRET_PROJECT_ID;
  const currentProjectName =
    projectField.value.id === ROOT_SECRET_PROJECT_ID
      ? t('Root')
      : projectField.value.name || t('Project');

  return (
    <>
      <ResourceSelectField
        name="targetTenant"
        label={t('Tenant')}
        fieldId="secret-target-tenant"
        service={PrivateTenants}
        fetchAll
        isRequired
        isDisabled={isEdit}
        placeholder={t('Search and select a tenant')}
        loadErrorTitle={t('Failed to fetch tenants')}
        filterItems={(tenant) => tenant.id !== 'system' && tenant.id !== 'shared'}
        selectedItem={
          isEdit && selectedTenant.id
            ? {
                id: selectedTenant.id,
                metadata: { name: selectedTenant.name || selectedTenant.id },
              }
            : undefined
        }
        onSelectResource={async (_value) => {
          await setFieldValue('targetProject', emptyResourceSelectValue(), false);
          await setFieldValue('metadata.project', '', false);
        }}
      />
      <FormGroup label={t('Project')} fieldId={PROJECT_FIELD_ID} isRequired>
        <Select
          id={`${PROJECT_FIELD_ID}-select`}
          isOpen={isProjectOpen}
          selected={projectField.value.id}
          onSelect={(_event, value) => {
            if (typeof value !== 'string') {
              return;
            }
            if (value === ROOT_SECRET_PROJECT_ID) {
              void projectHelpers.setValue({ id: ROOT_SECRET_PROJECT_ID, name: '' }, true);
              void projectHelpers.setTouched(true, false);
              void setFieldValue('metadata.project', '', true);
              setIsProjectOpen(false);
              return;
            }
            const selectedProject = projects.find((project) => project.metadata?.name === value);
            if (!selectedProject) {
              return;
            }
            const name = selectedProject.metadata?.name ?? '';
            void projectHelpers.setValue({ id: name, name }, true);
            void projectHelpers.setTouched(true, false);
            void setFieldValue('metadata.project', name, true);
            setIsProjectOpen(false);
          }}
          onOpenChange={setIsProjectOpen}
          toggle={(toggleRef) => (
            <MenuToggle
              ref={toggleRef}
              id={PROJECT_FIELD_ID}
              aria-label={t('Project')}
              aria-invalid={projectError ? true : undefined}
              aria-describedby={projectError ? `${PROJECT_FIELD_ID}-helper-error` : undefined}
              isExpanded={isProjectOpen}
              isDisabled={isEdit || !selectedTenant.id || projectsLoading || Boolean(projectsError)}
              isFullWidth
              onClick={() => setIsProjectOpen((open) => !open)}
            >
              {currentProjectName}
            </MenuToggle>
          )}
        >
          <SelectList>
            {showRootProject && (
              <SelectOption value={ROOT_SECRET_PROJECT_ID}>{t('Root')}</SelectOption>
            )}
            {projects.map((project) => (
              <SelectOption key={project.id} value={project.metadata?.name ?? ''}>
                {project.metadata?.name ?? project.id}
              </SelectOption>
            ))}
          </SelectList>
        </Select>
        <FormFieldHelper error={projectError} fieldId={PROJECT_FIELD_ID} />
      </FormGroup>
      {projectsError && (
        <Alert variant="danger" isInline title={t('Failed to fetch projects')}>
          {getErrorMessage(projectsError)}
        </Alert>
      )}
    </>
  );
};

export default SecretTargetScopeFields;
