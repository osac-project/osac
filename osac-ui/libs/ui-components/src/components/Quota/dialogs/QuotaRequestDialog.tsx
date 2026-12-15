import { useMemo } from 'react';
import {
  Alert,
  Button,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  ModalVariant,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Formik } from 'formik';
import * as Yup from 'yup';

import { QuotaLimitRequests, QuotaUsage } from '@osac/types';
import {
  useCreateResource,
  useGetResource,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import StepperBigIntField from '@osac/ui-components/components/Form/base/StepperBigIntField';
import TypeaheadField from '@osac/ui-components/components/Form/base/TypeaheadField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { INT64_MAX } from '@osac/ui-components/validation/number';

import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from '../utils/quotaDimensions';
import { pendingQuotaLimitRequestsFilter } from '../utils/quotaFilters';

interface QuotaRequestDialogProps {
  onClose: () => void;
  tenant: string;
}

interface QuotaRequestValues {
  dimension: string;
  adjustment?: bigint;
}

const signed = (value: bigint): string => (value >= 0n ? `+${value.toString()}` : value.toString());

const QuotaRequestDialog = ({ onClose, tenant }: QuotaRequestDialogProps) => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const createRequest = useCreateResource(QuotaLimitRequests, { invalidate: [QuotaUsage] });
  const { data: usageReply } = useGetResource(QuotaUsage, { tenant }, { enabled: tenant !== '' });
  const { data: pendingReply } = useListResource(
    QuotaLimitRequests,
    {
      filter: pendingQuotaLimitRequestsFilter(tenant, enabledServices),
      limit: 100,
    },
    { enabled: tenant !== '' },
  );
  const pendingDimensions = useMemo(
    () => (pendingReply?.items ?? []).map((request) => request.spec?.dimension ?? ''),
    [pendingReply?.items],
  );
  const suggestedDimensions = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions([
          ...(usageReply?.report?.dimensions ?? []).map((dimension) => dimension.dimension),
          ...(usageReply?.report?.projects ?? []).flatMap((project) =>
            project.dimensions.map((dimension) => dimension.dimension),
          ),
        ]),
        enabledServices,
      ).map((dimension) => dimension.id),
    [enabledServices, usageReply?.report],
  );
  const options = useMemo(
    () =>
      filterQuotaDimensions(
        describeQuotaDimensions([
          ...suggestedDimensions,
          ...quotaDimensionCatalog().map((entry) => entry.id),
        ]),
        enabledServices,
      ).sort((left, right) => left.label.localeCompare(right.label)),
    [enabledServices, suggestedDimensions],
  );

  const usageByDimension = useMemo(
    () =>
      new Map(
        (usageReply?.report?.dimensions ?? []).map((dimension) => [dimension.dimension, dimension]),
      ),
    [usageReply?.report],
  );

  const dimensionOptions = useMemo(
    () =>
      options.map((option) => ({ value: option.id, label: `${option.label} (${option.unit})` })),
    [options],
  );

  const validationSchema = useMemo(
    () =>
      Yup.object({
        dimension: Yup.string()
          .required(t('Select a dimension'))
          .test(
            'enabled',
            t('This dimension belongs to a service that is not enabled on this server.'),
            (value) => !value || isQuotaDimensionEnabled(value, enabledServices),
          )
          .test(
            'pending',
            t('A request for this dimension is already pending.'),
            (value) => !value || !pendingDimensions.includes(value),
          ),
        adjustment: Yup.mixed<bigint>()
          .test(
            'bigint',
            t('Must be a whole number'),
            (value) => value === undefined || typeof value === 'bigint',
          )
          .required(t('Enter an adjustment'))
          .test(
            'non-zero',
            t('A change of zero does nothing.'),
            (value) => value === undefined || value !== 0n,
          )
          .test(
            'resulting-min',
            t('The change would take the limit below 0.'),
            function (this: { parent: QuotaRequestValues }, value) {
              if (value === undefined) {
                return true;
              }
              const current = usageByDimension.get(this.parent.dimension)?.limit ?? 0n;
              return current + value >= 0n;
            },
          )
          .test(
            'resulting-max',
            t('The change would exceed the maximum limit.'),
            function (this: { parent: QuotaRequestValues }, value) {
              if (value === undefined) {
                return true;
              }
              const current = usageByDimension.get(this.parent.dimension)?.limit ?? 0n;
              return current + value <= INT64_MAX;
            },
          ),
      }),
    [enabledServices, pendingDimensions, usageByDimension, t],
  );

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen={true}
      onClose={onClose}
      aria-labelledby="quota-request-dialog-title"
    >
      <Formik<QuotaRequestValues>
        initialValues={{ dimension: '', adjustment: 0n }}
        validationSchema={validationSchema}
        validateOnMount
        onSubmit={async (values) => {
          try {
            const current = usageByDimension.get(values.dimension)?.limit ?? 0n;
            const requestedValue = current + (values.adjustment ?? 0n);
            await createRequest.mutateAsync({
              object: {
                metadata: {
                  name: quotaResourceName(values.dimension, Date.now().toString(36)),
                  tenant,
                },
                spec: {
                  dimension: values.dimension,
                  requestedValue,
                },
              },
            });
            addToast({ title: t('Quota change requested'), variant: 'success' });
            onClose();
          } catch {
            // ignore
          }
        }}
      >
        {({ values, isSubmitting, isValid, submitForm }) => {
          const info = values.dimension ? describeQuotaDimension(values.dimension) : undefined;
          const current = values.dimension
            ? (usageByDimension.get(values.dimension)?.limit ?? 0n)
            : undefined;
          const adjustment = values.adjustment ?? 0n;
          const resulting = current === undefined ? undefined : current + adjustment;
          const helperText =
            info && current !== undefined
              ? t(
                  'Current: {{current}} {{unit}} → New limit: {{next}} {{unit}} ({{delta}} {{unit}})',
                  {
                    current: current.toString(),
                    unit: info.unit,
                    next: (resulting ?? current).toString(),
                    delta: `${signed(adjustment)}`,
                  },
                )
              : undefined;
          return (
            <>
              <ModalHeader title={t('Request quota change')} labelId="quota-request-dialog-title" />
              <ModalBody>
                <Stack hasGutter>
                  <StackItem>
                    <OsacForm>
                      <TypeaheadField
                        name="dimension"
                        label={t('Dimension')}
                        fieldId="quota-request-dimension"
                        options={dimensionOptions}
                      />
                      <StepperBigIntField
                        name="adjustment"
                        label={
                          info ? t('Adjustment ({{unit}})', { unit: info.unit }) : t('Adjustment')
                        }
                        fieldId="quota-request-adjustment"
                        isRequired
                        placeholder="0"
                        helperText={helperText}
                        decrementAriaLabel={t('Decrease the adjustment')}
                        incrementAriaLabel={t('Increase the adjustment')}
                      />
                    </OsacForm>
                  </StackItem>
                  {createRequest.error ? (
                    <StackItem>
                      <Alert variant="danger" isInline title={t('Failed to request the change')}>
                        {getErrorMessage(createRequest.error)}
                      </Alert>
                    </StackItem>
                  ) : null}
                </Stack>
              </ModalBody>
              <ModalFooter>
                <Button
                  variant="primary"
                  onClick={() => void submitForm()}
                  isDisabled={!isValid || isSubmitting}
                  isLoading={isSubmitting}
                >
                  {t('Submit request')}
                </Button>
                <Button variant="link" onClick={onClose} isDisabled={isSubmitting}>
                  {t('Cancel')}
                </Button>
              </ModalFooter>
            </>
          );
        }}
      </Formik>
    </Modal>
  );
};

export default QuotaRequestDialog;
