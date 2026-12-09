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
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from '../utils/quotaDimensions';
import { pendingQuotaLimitRequestsFilter } from '../utils/quotaFilters';

interface QuotaRequestDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
}

interface QuotaRequestValues {
  dimension: string;
  requestedValue?: bigint;
}

const QuotaRequestDialog = ({ isOpen, onClose, tenant }: QuotaRequestDialogProps) => {
  const { t } = useTranslation();
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const createRequest = useCreateResource(QuotaLimitRequests);
  const { data: usageReply } = useGetResource(
    QuotaUsage,
    { tenant },
    { enabled: isOpen && tenant !== '' },
  );
  const { data: pendingReply } = useListResource(
    QuotaLimitRequests,
    {
      filter: pendingQuotaLimitRequestsFilter(tenant, enabledServices),
      limit: 100,
    },
    { enabled: isOpen && tenant !== '' },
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
        requestedValue: bigIntSchema(t, 0n).required(t('Enter a limit')),
      }),
    [enabledServices, pendingDimensions, t],
  );

  const dimensionOptions = useMemo(
    () =>
      options.map((option) => ({ value: option.id, label: `${option.label} (${option.unit})` })),
    [options],
  );

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen={isOpen}
      onClose={onClose}
      aria-labelledby="quota-request-dialog-title"
    >
      <Formik<QuotaRequestValues>
        key={isOpen ? 'open' : 'closed'}
        initialValues={{ dimension: '', requestedValue: undefined }}
        validationSchema={validationSchema}
        validateOnMount
        onSubmit={async (values, helpers) => {
          helpers.setStatus(undefined);
          try {
            await createRequest.mutateAsync({
              object: {
                metadata: {
                  name: quotaResourceName(values.dimension, Date.now().toString(36)),
                  tenant,
                },
                spec: {
                  dimension: values.dimension,
                  requestedValue: values.requestedValue ?? 0n,
                },
              },
            });
            addToast({ title: t('Quota increase requested'), variant: 'success' });
            onClose();
          } catch (caught) {
            helpers.setStatus(getErrorMessage(caught));
          } finally {
            helpers.setSubmitting(false);
          }
        }}
      >
        {({ values, status, isSubmitting, isValid, submitForm }) => {
          const info = values.dimension ? describeQuotaDimension(values.dimension) : undefined;
          return (
            <>
              <ModalHeader
                title={t('Request quota increase')}
                labelId="quota-request-dialog-title"
              />
              <ModalBody>
                <Stack hasGutter>
                  {status ? (
                    <StackItem>
                      <Alert variant="danger" isInline title={t('Failed to request the increase')}>
                        {status}
                      </Alert>
                    </StackItem>
                  ) : null}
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
                          info
                            ? t('Requested limit ({{unit}})', { unit: info.unit })
                            : t('Requested limit')
                        }
                        fieldId="quota-request-value"
                        isRequired
                        placeholder="0"
                      />
                    </OsacForm>
                  </StackItem>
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
