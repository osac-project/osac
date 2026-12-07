import { useEffect, useMemo, useState } from 'react';
import {
  Alert,
  Button,
  FormGroup,
  FormSelect,
  FormSelectOption,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
  TextInput,
} from '@patternfly/react-core';

import { QuotaScope, type QuotaThreshold } from '@osac/types';
import { useCreateQuotaThreshold, useUpdateQuotaThreshold } from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimension,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaThresholdDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  projects: readonly string[];
  existing?: QuotaThreshold;
  defaultProject?: string;
  dimensions?: readonly QuotaDimensionInfo[];
}

const QuotaThresholdDialog = ({
  isOpen,
  onClose,
  tenant,
  projects,
  existing,
  defaultProject = '',
  dimensions,
}: QuotaThresholdDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const createThreshold = useCreateQuotaThreshold();
  const updateThreshold = useUpdateQuotaThreshold();
  const [scope, setScope] = useState<QuotaScope>(QuotaScope.TENANT);
  const [project, setProject] = useState('');
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [percent, setPercent] = useState('');
  const [error, setError] = useState<string>();

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    const existingScope = existing?.spec?.scope ?? QuotaScope.TENANT;
    setScope(existingScope);
    setProject(existing?.metadata?.project || defaultProject);
    setDimension(existing?.spec?.dimension ?? '');
    setCustomDimension('');
    setPercent(existing?.spec?.percent?.toString() ?? '');
    setError(undefined);
  }, [defaultProject, existing, isOpen]);

  const options = useMemo(() => {
    const ids = new Set((dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id));
    if (existing?.spec?.dimension) {
      ids.add(existing.spec.dimension);
    }
    return [...ids]
      .map(describeQuotaDimension)
      .sort((left, right) => left.label.localeCompare(right.label));
  }, [dimensions, existing]);

  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const percentNumber = Number(percent);
  const isValid =
    dimensionId !== '' &&
    /^\d+$/.test(percent) &&
    percentNumber >= 1 &&
    percentNumber <= 100 &&
    (scope === QuotaScope.TENANT || project !== '');
  const isSaving = createThreshold.isPending || updateThreshold.isPending;
  const closeIfIdle = () => {
    if (!isSaving) {
      onClose();
    }
  };

  const save = async () => {
    if (!isValid) {
      return;
    }
    setError(undefined);
    const projectPath = scope === QuotaScope.TENANT ? '' : project;
    try {
      if (existing) {
        await updateThreshold.mutateAsync({
          object: {
            id: existing.id,
            metadata: {
              name: existing.metadata?.name ?? quotaResourceName('quota-threshold', dimensionId),
              tenant,
              project: projectPath,
              version: existing.metadata?.version,
            },
            spec: { dimension: dimensionId, percent: percentNumber, scope },
          },
          updateMask: { paths: ['spec.percent'] },
        });
      } else {
        await createThreshold.mutateAsync({
          object: {
            metadata: {
              name: quotaResourceName('quota-threshold', dimensionId),
              tenant,
              project: projectPath,
            },
            spec: { dimension: dimensionId, percent: percentNumber, scope },
          },
        });
      }
      addToast({
        title: existing ? t('Warning threshold updated') : t('Warning threshold created'),
        variant: 'success',
      });
      onClose();
    } catch (caught) {
      setError(getErrorMessage(caught));
    }
  };

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen={isOpen}
      onClose={closeIfIdle}
      aria-labelledby="quota-threshold-dialog-title"
    >
      <ModalHeader
        title={existing ? t('Edit warning threshold') : t('Set warning threshold')}
        labelId="quota-threshold-dialog-title"
      />
      <ModalBody>
        <Stack hasGutter>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to save the threshold')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
          <StackItem>
            <OsacForm>
              <FormGroup label={t('Scope')} fieldId="quota-threshold-scope" isRequired>
                <FormSelect
                  id="quota-threshold-scope"
                  value={String(scope)}
                  isDisabled={!!existing}
                  onChange={(_event, next) => setScope(Number(next) as QuotaScope)}
                  aria-label={t('Threshold scope')}
                >
                  <FormSelectOption value={String(QuotaScope.TENANT)} label={t('Entire tenant')} />
                  <FormSelectOption
                    value={String(QuotaScope.PROJECT)}
                    label={t('Specific project')}
                  />
                </FormSelect>
              </FormGroup>
              {scope === QuotaScope.PROJECT ? (
                <FormGroup label={t('Project')} fieldId="quota-threshold-project" isRequired>
                  <FormSelect
                    id="quota-threshold-project"
                    value={project}
                    isDisabled={!!existing}
                    onChange={(_event, next) => setProject(next)}
                    aria-label={t('Project')}
                  >
                    <FormSelectOption value="" label={t('Select a project')} isPlaceholder />
                    {projects.map((projectPath) => (
                      <FormSelectOption key={projectPath} value={projectPath} label={projectPath} />
                    ))}
                  </FormSelect>
                </FormGroup>
              ) : null}
              <QuotaDimensionField
                dimension={dimension}
                customDimension={customDimension}
                options={options}
                isDisabled={!!existing}
                onDimensionChange={setDimension}
                onCustomDimensionChange={setCustomDimension}
              />
              <FormGroup
                label={
                  info
                    ? t('Warning at percent of {{unit}} limit', { unit: info.unit })
                    : t('Warning percent')
                }
                fieldId="quota-threshold-percent"
                isRequired
              >
                <TextInput
                  id="quota-threshold-percent"
                  type="text"
                  inputMode="numeric"
                  value={percent}
                  onChange={(_event, next) => setPercent(next.replace(/[^0-9]/g, ''))}
                  aria-label={t('Warning threshold percent')}
                  placeholder="80"
                />
              </FormGroup>
            </OsacForm>
          </StackItem>
        </Stack>
      </ModalBody>
      <ModalFooter>
        <Button
          variant="primary"
          onClick={() => void save()}
          isDisabled={!isValid || isSaving}
          isLoading={isSaving}
        >
          {existing ? t('Save') : t('Create')}
        </Button>
        <Button variant="link" onClick={closeIfIdle} isDisabled={isSaving}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default QuotaThresholdDialog;
