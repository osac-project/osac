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

import { QuotaScope, type QuotaThreshold } from '@osac/types';
import {
  useCreateQuotaThreshold,
  useEnabledQuotaServices,
  useUpdateQuotaThreshold,
} from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimension,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaThresholdDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  existing?: QuotaThreshold;
  dimensions?: readonly QuotaDimensionInfo[];
}

/** A tenant-wide warning threshold. Project thresholds are not exposed yet. */
const QuotaThresholdDialog = ({
  isOpen,
  onClose,
  tenant,
  existing,
  dimensions,
}: QuotaThresholdDialogProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const createThreshold = useCreateQuotaThreshold();
  const updateThreshold = useUpdateQuotaThreshold();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [percent, setPercent] = useState('');
  const [error, setError] = useState<string>();

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension(existing?.spec?.dimension ?? '');
    setCustomDimension('');
    setPercent(existing?.spec?.percent?.toString() ?? '');
    setError(undefined);
  }, [existing, isOpen]);

  const options = useMemo(() => {
    const ids = new Set((dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id));
    if (existing?.spec?.dimension) {
      ids.add(existing.spec.dimension);
    }
    return [...ids]
      .filter((id) => isQuotaDimensionEnabled(id, enabledServices))
      .map(describeQuotaDimension)
      .sort((left, right) => left.label.localeCompare(right.label));
  }, [dimensions, enabledServices, existing]);

  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const percentNumber = Number(percent);
  const disabledDimension =
    dimensionId !== '' && !isQuotaDimensionEnabled(dimensionId, enabledServices);
  const isValid =
    dimensionId !== '' &&
    !disabledDimension &&
    /^\d+$/.test(percent) &&
    percentNumber >= 1 &&
    percentNumber <= 100;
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
    try {
      if (existing) {
        await updateThreshold.mutateAsync({
          object: {
            id: existing.id,
            metadata: {
              name: existing.metadata?.name ?? quotaResourceName(dimensionId),
              tenant,
              project: '',
              version: existing.metadata?.version,
            },
            spec: { dimension: dimensionId, percent: percentNumber, scope: QuotaScope.TENANT },
          },
          updateMask: { paths: ['spec.percent'] },
          lock: true,
        });
      } else {
        await createThreshold.mutateAsync({
          object: {
            metadata: { name: quotaResourceName(dimensionId), tenant, project: '' },
            spec: { dimension: dimensionId, percent: percentNumber, scope: QuotaScope.TENANT },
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
                {disabledDimension ? (
                  <Content component="p">
                    {t('This dimension belongs to a service that is not enabled on this server.')}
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

export default QuotaThresholdDialog;
