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

import type { QuotaThreshold } from '@osac/types';
import { useEnabledQuotaServices, useSaveTenantThreshold } from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import {
  describeQuotaDimension,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
} from './quotaDimensions';

interface QuotaThresholdDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  existing?: QuotaThreshold;
  initialDimension?: string;
  takenDimensions?: readonly string[];
  suggestedDimensions?: readonly string[];
}

/** A tenant-wide warning threshold. Project thresholds are not exposed yet. */
const QuotaThresholdDialog = ({
  isOpen,
  onClose,
  tenant,
  existing,
  initialDimension,
  takenDimensions = [],
  suggestedDimensions = [],
}: QuotaThresholdDialogProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const { save: saveThreshold, isSaving } = useSaveTenantThreshold();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [percent, setPercent] = useState('');
  const [error, setError] = useState<string>();
  const [submitted, setSubmitted] = useState(false);

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension(existing?.spec?.dimension ?? initialDimension ?? '');
    setCustomDimension('');
    setPercent(existing?.spec?.percent?.toString() ?? '');
    setError(undefined);
    setSubmitted(false);
  }, [existing, initialDimension, isOpen]);

  const options = useMemo(() => {
    const ids = new Set(suggestedDimensions);
    if (existing?.spec?.dimension) {
      ids.add(existing.spec.dimension);
    }
    return filterQuotaDimensions([...ids].map(describeQuotaDimension), enabledServices).sort(
      (left, right) => left.label.localeCompare(right.label),
    );
  }, [enabledServices, existing, suggestedDimensions]);

  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const percentNumber = Number(percent);
  const disabledDimension =
    dimensionId !== '' && !isQuotaDimensionEnabled(dimensionId, enabledServices);
  const duplicate =
    !existing && !submitted && dimensionId !== '' && takenDimensions.includes(dimensionId);
  const missingLimit =
    !existing && dimensionId !== '' && !suggestedDimensions.includes(dimensionId);
  const invalidPercent =
    percent !== '' && (!/^\d+$/.test(percent) || percentNumber < 1 || percentNumber > 100);
  const dimensionInvalid = duplicate || disabledDimension || missingLimit;
  const helpId = 'quota-threshold-help';
  const isValid =
    dimensionId !== '' &&
    !disabledDimension &&
    !duplicate &&
    !missingLimit &&
    /^\d+$/.test(percent) &&
    percentNumber >= 1 &&
    percentNumber <= 100;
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
      await saveThreshold({
        tenant,
        dimension: dimensionId,
        percent: percentNumber,
        existing,
      });
      addToast({
        title: existing ? t('Warning threshold updated') : t('Warning threshold created'),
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
                isInvalid={dimensionInvalid}
                describedBy={helpId}
                onDimensionChange={setDimension}
                onCustomDimensionChange={setCustomDimension}
              />
              <FormGroup
                label={info ? t('Warning at (% of limit)') : t('Warning percent')}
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
                  aria-describedby={helpId}
                  aria-invalid={invalidPercent}
                  validated={invalidPercent ? 'error' : 'default'}
                  placeholder="80"
                />
                <div id={helpId}>
                  {disabledDimension ? (
                    <Content component="p">
                      {t('This dimension belongs to a service that is not enabled on this server.')}
                    </Content>
                  ) : null}
                  {missingLimit ? (
                    <Content component="p">
                      {t(
                        'This dimension has no limit yet. The provider must set a default or override before a threshold can watch it.',
                      )}
                    </Content>
                  ) : null}
                  {duplicate ? (
                    <Content component="p">
                      {t(
                        'This dimension already has a warning threshold. Edit that threshold instead of creating another.',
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

export default QuotaThresholdDialog;
