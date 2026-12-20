import { useEffect, useMemo, useRef } from 'react';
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
import { Formik, useFormikContext } from 'formik';
import * as Yup from 'yup';

import { QuotaLimitRequests, QuotaUsage } from '@osac/types';
import {
  useCreateResource,
  useGetResource,
  useListResource,
} from '@osac/ui-components/api/use-resource';
import BigIntField from '@osac/ui-components/components/Form/base/BigIntField';
import TypeaheadField from '@osac/ui-components/components/Form/base/TypeaheadField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { bigIntSchema } from '@osac/ui-components/validation/number';

import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  formatQuotaValue,
  formatSignedQuotaValue,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from '../utils/quotaDimensions';
import { pendingQuotaLimitRequestsFilter } from '../utils/quotaFilters';
import { REQUESTED_DELTA_ANNOTATION } from '../utils/requestDelta';

interface QuotaRequestDialogProps {
  onClose: () => void;
  tenant: string;
}

interface QuotaRequestValues {
  dimension: string;
  /** Absolute target for the limit; a lower target is a decrease request. */
  requestedValue?: bigint;
}

const UsageValidationSync = ({ usage }: { usage: unknown }) => {
  const { validateForm } = useFormikContext();
  const validateRef = useRef(validateForm);

  useEffect(() => {
    validateRef.current = validateForm;
  }, [validateForm]);

  useEffect(() => {
    void validateRef.current();
  }, [usage]);

  return null;
};

const QuotaRequestDialog = ({ onClose, tenant }: QuotaRequestDialogProps) => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const createRequest = useCreateResource(QuotaLimitRequests, { invalidate: [QuotaUsage] });
  const {
    data: usageReply,
    isLoading: usageLoading,
    error: usageError,
  } = useGetResource(QuotaUsage, { tenant }, { enabled: tenant !== '' });
  const usageReady = usageReply !== undefined && !usageLoading && !usageError;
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
        requestedValue: bigIntSchema(t, 0n)
          .required(t('Enter a limit'))
          .test(
            'no-change',
            t('The new limit matches the current limit.'),
            function (this: { parent: QuotaRequestValues }, value) {
              if (value === undefined || !this.parent.dimension) {
                return true;
              }
              const current = usageByDimension.get(this.parent.dimension)?.limit;
              return current === undefined || value !== current;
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
        initialValues={{ dimension: '', requestedValue: undefined }}
        validationSchema={validationSchema}
        validateOnMount
        onSubmit={async (values) => {
          if (!usageReady) {
            return;
          }
          try {
            const current = usageByDimension.get(values.dimension)?.limit ?? 0n;
            const requestedValue = values.requestedValue ?? 0n;
            await createRequest.mutateAsync({
              object: {
                metadata: {
                  name: quotaResourceName(values.dimension, Date.now().toString(36)),
                  tenant,
                  annotations: {
                    [REQUESTED_DELTA_ANNOTATION]: (requestedValue - current).toString(),
                  },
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
          const current =
            values.dimension && usageReady
              ? (usageByDimension.get(values.dimension)?.limit ?? 0n)
              : undefined;
          const requestedValue = values.requestedValue;
          const helperText =
            info && current !== undefined && requestedValue !== undefined
              ? t('Current: {{current}} → New limit: {{next}} ({{delta}})', {
                  current: formatQuotaValue(current, info.unit),
                  next: formatQuotaValue(requestedValue, info.unit),
                  delta: formatSignedQuotaValue(requestedValue - current, info.unit),
                })
              : undefined;
          return (
            <>
              <UsageValidationSync usage={usageReply} />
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
                      <BigIntField
                        name="requestedValue"
                        label={
                          info ? t('New limit ({{unit}})', { unit: info.unit }) : t('New limit')
                        }
                        fieldId="quota-request-value"
                        isRequired
                        placeholder={current === undefined ? '0' : current.toString()}
                        helperText={
                          usageError
                            ? undefined
                            : usageLoading && values.dimension
                              ? t('Loading current limit…')
                              : helperText
                        }
                      />
                    </OsacForm>
                  </StackItem>
                  {usageError ? (
                    <StackItem>
                      <Alert
                        variant="danger"
                        isInline
                        title={t('Failed to load the current limit')}
                      >
                        {getErrorMessage(usageError)}
                      </Alert>
                    </StackItem>
                  ) : null}
                  {createRequest.error ? (
                    <StackItem>
                      <Alert
                        variant="danger"
                        isInline
                        title={t('Failed to request the quota change')}
                      >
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
                  isDisabled={!isValid || isSubmitting || !usageReady}
                  isLoading={isSubmitting || usageLoading}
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
