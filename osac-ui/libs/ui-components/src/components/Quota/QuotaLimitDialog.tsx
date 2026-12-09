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
import {
  useCreateQuotaLimit,
  useEnabledQuotaServices,
  useUpdateQuotaLimit,
} from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import type { QuotaDimensionCeiling, QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimension,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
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
  catalog?: readonly QuotaDimensionInfo[];
  maxDimensions?: readonly QuotaDimensionCeiling[];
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
  catalog,
  maxDimensions,
}: QuotaLimitDialogProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const createLimit = useCreateQuotaLimit();
  const updateLimit = useUpdateQuotaLimit();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [value, setValue] = useState('');
  const [error, setError] = useState<string>();
  const [submitted, setSubmitted] = useState(false);

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension(existing?.spec?.dimension ?? initialDimension ?? '');
    setCustomDimension('');
    setValue(existing?.spec?.value?.toString() ?? '');
    setError(undefined);
    setSubmitted(false);
  }, [existing, initialDimension, isOpen]);

  const projectScope = scope === QuotaScope.PROJECT && project !== '';

  const dimensionOptions = useMemo(() => {
    // A project limit can only distribute an existing tenant ceiling, so the
    // project dialog offers only the dimensions the tenant already has.
    const ids = new Set([
      ...suggestedDimensions,
      ...(projectScope ? [] : (catalog ?? quotaDimensionCatalog()).map((entry) => entry.id)),
    ]);
    return filterQuotaDimensions([...ids].map(describeQuotaDimension), enabledServices).sort(
      (left, right) => left.label.localeCompare(right.label),
    );
  }, [catalog, enabledServices, projectScope, suggestedDimensions]);

  const dimensionId = customDimension.trim() || dimension;
  const selectedInfo = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const maxValue = maxDimensions?.find((entry) => entry.dimension === dimensionId)?.limit;
  const missingCeiling = projectScope && dimensionId !== '' && maxValue === undefined;
  const duplicate =
    !existing &&
    !submitted &&
    dimensionId !== '' &&
    takenDimensions.some((taken) => taken === dimensionId);
  const disabledDimension =
    dimensionId !== '' && !isQuotaDimensionEnabled(dimensionId, enabledServices);
  const exceedsMax = maxValue !== undefined && isQuotaValue(value) && BigInt(value) > maxValue;
  const invalidValue = value !== '' && (!isQuotaValue(value) || exceedsMax);
  const dimensionInvalid = duplicate || disabledDimension || missingCeiling;
  const isValid =
    dimensionId !== '' &&
    !duplicate &&
    !disabledDimension &&
    !missingCeiling &&
    isQuotaValue(value) &&
    !exceedsMax;
  const helpId = 'quota-limit-help';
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
    setSubmitted(true);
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
        title: projectScope
          ? existing
            ? t('Project limit updated')
            : t('Project limit created')
          : existing
            ? t('Tenant override updated')
            : t('Tenant override created'),
        variant: 'success',
      });
      onClose();
    } catch (caught) {
      setSubmitted(false);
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
        title={
          projectScope
            ? existing
              ? t('Edit project limit')
              : t('Set project limit')
            : existing
              ? t('Edit tenant override')
              : t('Set tenant override')
        }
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
          {!projectScope ? (
            <StackItem>
              <Content component="p">{t('Tenant: {{tenant}}', { tenant })}</Content>
            </StackItem>
          ) : null}
          <StackItem>
            <OsacForm>
              <QuotaDimensionField
                dimension={dimension}
                customDimension={customDimension}
                options={dimensionOptions}
                isDisabled={!!existing}
                isInvalid={dimensionInvalid}
                describedBy={helpId}
                onDimensionChange={setDimension}
                onCustomDimensionChange={setCustomDimension}
              />
              <FormGroup
                label={
                  selectedInfo
                    ? projectScope
                      ? t('Project limit ({{unit}})', { unit: selectedInfo.unit })
                      : t('Override ({{unit}})', { unit: selectedInfo.unit })
                    : projectScope
                      ? t('Project limit')
                      : t('Override')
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
                  aria-describedby={helpId}
                  aria-invalid={invalidValue}
                  validated={invalidValue ? 'error' : 'default'}
                  placeholder="0"
                />
                <div id={helpId}>
                  {duplicate ? (
                    <Content component="p">
                      {t(
                        'This dimension already has a limit in this scope. Edit that limit instead of creating another.',
                      )}
                    </Content>
                  ) : null}
                  {disabledDimension ? (
                    <Content component="p">
                      {t('This dimension belongs to a service that is not enabled on this server.')}
                    </Content>
                  ) : null}
                  {maxValue !== undefined && selectedInfo ? (
                    <Content component="p">
                      {t('Maximum {{max}} {{unit}} allowed by the current ceiling.', {
                        max: maxValue.toString(),
                        unit: selectedInfo.unit,
                      })}
                    </Content>
                  ) : null}
                  {missingCeiling ? (
                    <Content component="p">
                      {t(
                        'This dimension has no ceiling yet. The provider must set a default or override before this project limit can take effect.',
                      )}
                    </Content>
                  ) : null}
                  {value === '0' ? (
                    <Content component="p">
                      {projectScope
                        ? t(
                            'A limit of 0 blocks new usage for this dimension. Clear the limit to inherit the current ceiling.',
                          )
                        : t(
                            'A limit of 0 blocks new usage for this dimension. Clear the override to fall back to the platform default.',
                          )}
                    </Content>
                  ) : null}
                </div>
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
