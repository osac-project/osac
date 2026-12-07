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

import { useCreateQuotaLimitRequest } from '@osac/ui-components/api/v1/quota';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaDimensionField from './QuotaDimensionField';
import { describeQuotaDimension, quotaDimensionCatalog } from './quotaDimensions';

interface QuotaRequestDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  pendingDimensions: readonly string[];
  suggestedDimensions?: readonly string[];
}

const requestName = (dimension: string): string =>
  `request-${dimension
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 40)}-${Date.now().toString(36)}`;

const QuotaRequestDialog = ({
  isOpen,
  onClose,
  tenant,
  pendingDimensions,
  suggestedDimensions = [],
}: QuotaRequestDialogProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const createRequest = useCreateQuotaLimitRequest();
  const [dimension, setDimension] = useState('');
  const [customDimension, setCustomDimension] = useState('');
  const [value, setValue] = useState('');
  const [error, setError] = useState<string>();

  useEffect(() => {
    if (!isOpen) {
      return;
    }
    setDimension('');
    setCustomDimension('');
    setValue('');
    setError(undefined);
  }, [isOpen]);

  const options = useMemo(() => {
    const ids = new Set<string>([
      ...suggestedDimensions,
      ...quotaDimensionCatalog().map((entry) => entry.id),
    ]);
    return [...ids]
      .filter((id) => !pendingDimensions.includes(id))
      .map(describeQuotaDimension)
      .sort((left, right) => left.label.localeCompare(right.label));
  }, [pendingDimensions, suggestedDimensions]);

  const isSaving = createRequest.isPending;
  const closeIfIdle = () => {
    if (!isSaving) {
      onClose();
    }
  };
  const dimensionId = customDimension.trim() || dimension;
  const info = dimensionId ? describeQuotaDimension(dimensionId) : undefined;
  const isValid =
    dimensionId !== '' && !pendingDimensions.includes(dimensionId) && /^\d+$/.test(value);

  const save = async () => {
    if (!isValid) {
      return;
    }
    setError(undefined);
    try {
      await createRequest.mutateAsync({
        object: {
          metadata: { name: requestName(dimensionId), tenant },
          spec: { dimension: dimensionId, requestedValue: BigInt(value) },
        },
      });
      addToast({ title: t('Quota increase requested'), variant: 'success' });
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
                  placeholder="0"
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
