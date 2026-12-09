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

import type { QuotaDefaultLimit } from '@osac/types';
import {
  useCreateQuotaDefaultLimit,
  useDeleteQuotaDefaultLimit,
  useEnabledQuotaServices,
  useUpdateQuotaDefaultLimit,
} from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
  isQuotaValue,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaDefaultLimitDialogProps {
  isOpen: boolean;
  onClose: () => void;
  existing?: QuotaDefaultLimit;
  takenDimensions?: readonly string[];
  initialDimension?: string;
  dimensions?: readonly QuotaDimensionInfo[];
}

const QuotaDefaultLimitDialog = ({
  isOpen,
  onClose,
  existing,
  takenDimensions = [],
  initialDimension,
  dimensions,
}: QuotaDefaultLimitDialogProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const createDefault = useCreateQuotaDefaultLimit();
  const updateDefault = useUpdateQuotaDefaultLimit();
  const deleteDefault = useDeleteQuotaDefaultLimit();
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

  const options = useMemo(() => {
    const ids = new Set((dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id));
    if (existing?.spec?.dimension) {
      ids.add(existing.spec.dimension);
    }
    if (initialDimension) {
      ids.add(initialDimension);
    }
    return filterQuotaDimensions(describeQuotaDimensions([...ids]), enabledServices);
  }, [dimensions, enabledServices, existing, initialDimension]);

  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const duplicate =
    !existing &&
    !submitted &&
    dimensionId !== '' &&
    takenDimensions.some((taken) => taken === dimensionId);
  const disabledDimension =
    dimensionId !== '' && !isQuotaDimensionEnabled(dimensionId, enabledServices);
  const invalidValue = value !== '' && !isQuotaValue(value);
  const dimensionInvalid = duplicate || disabledDimension;
  const isValid = dimensionId !== '' && !duplicate && !disabledDimension && isQuotaValue(value);
  const helpId = 'quota-default-help';
  const isSaving = createDefault.isPending || updateDefault.isPending || deleteDefault.isPending;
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
      if (value === '0') {
        // 0 means no default; clearing keeps one meaning instead of storing a
        // zero default that reads differently from an absent one.
        if (existing) {
          await deleteDefault.mutateAsync({ id: existing.id });
          addToast({ title: t('Default limit cleared'), variant: 'success' });
        } else {
          addToast({ title: t('No default limit set'), variant: 'info' });
        }
        onClose();
        return;
      }
      if (existing) {
        await updateDefault.mutateAsync({
          object: {
            id: existing.id,
            metadata: { version: existing.metadata?.version },
            spec: { dimension: dimensionId, value: BigInt(value) },
          },
          updateMask: { paths: ['spec.value'] },
          lock: true,
        });
      } else {
        await createDefault.mutateAsync({
          object: {
            metadata: { name: quotaResourceName(dimensionId) },
            spec: { dimension: dimensionId, value: BigInt(value) },
          },
        });
      }
      addToast({
        title: existing ? t('Default limit updated') : t('Default limit created'),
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
      aria-labelledby="quota-default-dialog-title"
    >
      <ModalHeader
        title={existing ? t('Edit default limit') : t('Set default limit')}
        labelId="quota-default-dialog-title"
      />
      <ModalBody>
        <Stack hasGutter>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to save the default limit')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
          <StackItem>
            <Content component="p">
              {t(
                'A default applies to every tenant without an override. A dimension with no default has limit 0.',
              )}
            </Content>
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
                label={
                  info ? t('Default limit ({{unit}})', { unit: info.unit }) : t('Default limit')
                }
                fieldId="quota-default-value"
                isRequired
              >
                <TextInput
                  id="quota-default-value"
                  type="text"
                  inputMode="numeric"
                  value={value}
                  onChange={(_event, next) => setValue(next.replace(/[^0-9]/g, ''))}
                  aria-label={t('Default quota limit value')}
                  aria-describedby={helpId}
                  aria-invalid={invalidValue}
                  validated={invalidValue ? 'error' : 'default'}
                  placeholder="0"
                />
                <div id={helpId}>
                  {duplicate ? (
                    <Content component="p">
                      {t(
                        'This dimension already has a default limit. Edit that limit instead of creating another.',
                      )}
                    </Content>
                  ) : null}
                  {disabledDimension ? (
                    <Content component="p">
                      {t('This dimension belongs to a service that is not enabled on this server.')}
                    </Content>
                  ) : null}
                  {value === '0' ? (
                    <Content component="p">
                      {t('A value of 0 clears the default, so the dimension has limit 0.')}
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

export default QuotaDefaultLimitDialog;
