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

import {
  useCreateQuotaLimitRequest,
  useEnabledQuotaServices,
} from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import {
  describeQuotaDimension,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
  isQuotaValue,
  quotaDimensionCatalog,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaRequestDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  pendingDimensions: readonly string[];
  suggestedDimensions?: readonly string[];
}

const QuotaRequestDialog = ({
  isOpen,
  onClose,
  tenant,
  pendingDimensions,
  suggestedDimensions = [],
}: QuotaRequestDialogProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { addToast } = useToast();
  const createRequest = useCreateQuotaLimitRequest();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [value, setValue] = useState('');
  const [error, setError] = useState<string>();
  const [submitted, setSubmitted] = useState(false);

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension('');
    setCustomDimension('');
    setValue('');
    setError(undefined);
    setSubmitted(false);
  }, [isOpen]);

  const options = useMemo(() => {
    const ids = new Set<string>([
      ...suggestedDimensions,
      ...quotaDimensionCatalog().map((entry) => entry.id),
    ]);
    return filterQuotaDimensions(
      [...ids]
        .filter((id) => submitted || !pendingDimensions.includes(id))
        .map(describeQuotaDimension),
      enabledServices,
    ).sort((left, right) => left.label.localeCompare(right.label));
  }, [enabledServices, pendingDimensions, submitted, suggestedDimensions]);

  const isSaving = createRequest.isPending;
  const closeIfIdle = () => {
    if (!isSaving) {
      onClose();
    }
  };
  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const disabledDimension =
    dimensionId !== '' && !isQuotaDimensionEnabled(dimensionId, enabledServices);
  const pending = !submitted && dimensionId !== '' && pendingDimensions.includes(dimensionId);
  const invalidValue = value !== '' && !isQuotaValue(value);
  const dimensionInvalid = disabledDimension || pending;
  const isValid = dimensionId !== '' && !disabledDimension && !pending && isQuotaValue(value);
  const helpId = 'quota-request-help';

  const save = async () => {
    if (!isValid) {
      return;
    }
    setError(undefined);
    setSubmitted(true);
    try {
      await createRequest.mutateAsync({
        object: {
          metadata: { name: quotaResourceName(dimensionId, Date.now().toString(36)), tenant },
          spec: { dimension: dimensionId, requestedValue: BigInt(value) },
        },
      });
      addToast({ title: t('Quota increase requested'), variant: 'success' });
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
      aria-labelledby="quota-request-dialog-title"
    >
      <ModalHeader title={t('Request quota increase')} labelId="quota-request-dialog-title" />
      <ModalBody>
        <Stack hasGutter>
          {error ? (
            <StackItem>
              <Alert variant="danger" isInline title={t('Failed to request the increase')}>
                {error}
              </Alert>
            </StackItem>
          ) : null}
          <StackItem>
            <Content component="p">
              {t(
                'One pending request exists per dimension. A Cloud Provider Admin approves or denies it.',
              )}
            </Content>
            <OsacForm>
              <QuotaDimensionField
                dimension={dimension}
                customDimension={customDimension}
                options={options}
                isInvalid={dimensionInvalid}
                describedBy={helpId}
                onDimensionChange={setDimension}
                onCustomDimensionChange={setCustomDimension}
              />
              <FormGroup
                label={
                  info ? t('Requested limit ({{unit}})', { unit: info.unit }) : t('Requested limit')
                }
                fieldId="quota-request-value"
                isRequired
              >
                <TextInput
                  id="quota-request-value"
                  type="text"
                  inputMode="numeric"
                  value={value}
                  onChange={(_event, next) => setValue(next.replace(/[^0-9]/g, ''))}
                  aria-label={t('Requested quota value')}
                  aria-describedby={helpId}
                  aria-invalid={invalidValue}
                  validated={invalidValue ? 'error' : 'default'}
                  placeholder="0"
                />
                <div id={helpId}>
                  {disabledDimension ? (
                    <Content component="p">
                      {t('This dimension belongs to a service that is not enabled on this server.')}
                    </Content>
                  ) : null}
                  {pending ? (
                    <Content component="p">
                      {t('A request for this dimension is already pending.')}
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
          isDisabled={!isValid || createRequest.isPending}
          isLoading={createRequest.isPending}
        >
          {t('Submit request')}
        </Button>
        <Button variant="link" onClick={closeIfIdle} isDisabled={isSaving}>
          {t('Cancel')}
        </Button>
      </ModalFooter>
    </Modal>
  );
};

export default QuotaRequestDialog;
