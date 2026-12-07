import { useEffect, useMemo, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  FormGroup,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
  TextInput,
} from '@patternfly/react-core';

import { type QuotaLimit, QuotaScope } from '@osac/types';
import { useCreateQuotaLimit, useUpdateQuotaLimit } from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  type QuotaDimensionCeiling,
  describeQuotaDimension,
  isQuotaValue,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaLimitDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  project: string;
  scope: QuotaScope;
  existing?: QuotaLimit;
  suggestedDimensions: readonly string[];
  takenDimensions?: readonly string[];
  initialDimension?: string;
  maxDimensions?: readonly QuotaDimensionCeiling[];
  catalog?: readonly QuotaDimensionInfo[];
}

const QuotaLimitDialog = ({
  isOpen,
  onClose,
  tenant,
  project,
  scope,
  existing,
  suggestedDimensions,
  takenDimensions = [],
  initialDimension,
  maxDimensions,
  catalog,
}: QuotaLimitDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const createLimit = useCreateQuotaLimit();
  const updateLimit = useUpdateQuotaLimit();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [value, setValue] = useState('');
  const [error, setError] = useState<string>();

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension(existing?.spec?.dimension ?? initialDimension ?? '');
    setCustomDimension('');
    setValue(existing?.spec?.value?.toString() ?? '');
    setError(undefined);
  }, [existing, initialDimension, isOpen]);

  const dimensionOptions = useMemo(() => {
    const taken = new Set(takenDimensions);
    return [
      ...suggestedDimensions,
      ...(catalog ?? quotaDimensionCatalog()).map((entry) => entry.id),
    ]
      .filter((id) => !taken.has(id) || id === existing?.spec?.dimension || id === initialDimension)
      .map(describeQuotaDimension)
      .sort((left, right) => left.label.localeCompare(right.label));
  }, [catalog, existing, initialDimension, suggestedDimensions, takenDimensions]);

  const dimensionId = customDimension.trim() || dimension;
  const selectedInfo = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const maxValue = maxDimensions?.find((entry) => entry.dimension === dimensionId)?.limit;
  const missingCeiling = scope === QuotaScope.PROJECT && maxValue === undefined;
  const duplicate =
    !existing && dimensionId !== '' && takenDimensions.some((taken) => taken === dimensionId);
  const isValid =
    dimensionId !== '' &&
    !duplicate &&
    !missingCeiling &&
    isQuotaValue(value) &&
    (maxValue === undefined || BigInt(value) <= maxValue);
  const isSaving = createLimit.isPending || updateLimit.isPending;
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
    try {
      if (existing) {
        await updateLimit.mutateAsync({
          object: {
            id: existing.id,
            metadata: {
              name: existing.metadata?.name ?? quotaResourceName(dimensionId),
              tenant,
              project,
              version: existing.metadata?.version,
            },
            spec: { dimension: dimensionId, value: BigInt(value) },
          },
          updateMask: { paths: ['spec.value'] },
          lock: true,
        });
      } else {
        await createLimit.mutateAsync({
          object: {
            metadata: { name: quotaResourceName(dimensionId), tenant, project },
            spec: { dimension: dimensionId, value: BigInt(value), scope },
          },
        });
      }
      addToast({
        title: existing ? t('Quota limit updated') : t('Quota limit created'),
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
      aria-labelledby="quota-limit-dialog-title"
    >
      <ModalHeader
        title={existing ? t('Edit quota limit') : t('Set quota limit')}
        labelId="quota-limit-dialog-title"
      />
      <ModalBody>
        <Stack hasGutter>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to save the quota limit')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
          <StackItem>
            <OsacForm>
              <QuotaDimensionField
                dimension={dimension}
                customDimension={customDimension}
                options={dimensionOptions}
                isDisabled={!!existing}
                onDimensionChange={setDimension}
                onCustomDimensionChange={setCustomDimension}
              />
              <FormGroup
                label={
                  selectedInfo ? t('Limit ({{unit}})', { unit: selectedInfo.unit }) : t('Limit')
                }
                fieldId="quota-limit-value"
                isRequired
              >
                <TextInput
                  id="quota-limit-value"
                  type="text"
                  inputMode="numeric"
                  value={value}
                  onChange={(_event, next) => setValue(next.replace(/[^0-9]/g, ''))}
                  aria-label={t('Quota limit value')}
                  placeholder="0"
                />
                {maxValue !== undefined && selectedInfo ? (
                  <Content component="p">
                    {t('Maximum {{max}} {{unit}} from the parent project or tenant ceiling.', {
                      max: maxValue.toString(),
                      unit: selectedInfo.unit,
                    })}
                  </Content>
                ) : null}
                {duplicate ? (
                  <Content component="p">
                    {t(
                      'This dimension already has a limit in this scope. Edit that limit instead of creating another.',
                    )}
                  </Content>
                ) : null}
                {missingCeiling ? (
                  <Content component="p">
                    {t(
                      'The tenant has no limit for this dimension yet. The provider must set a default or override before this project limit can take effect.',
                    )}
                  </Content>
                ) : null}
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

export default QuotaLimitDialog;
