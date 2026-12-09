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

import { type QuotaDefaultLimit, QuotaDefaultLimits, QuotaUsage } from '@osac/types';
import {
  useCreateResource,
  useDeleteResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import BigIntField from '@osac/ui-components/components/Form/base/BigIntField';
import TypeaheadField from '@osac/ui-components/components/Form/base/TypeaheadField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { bigIntSchema } from '@osac/ui-components/validation/number';

import type { QuotaDimensionInfo } from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from '../utils/quotaDimensions';

interface QuotaDefaultLimitDialogProps {
  isOpen: boolean;
  onClose: () => void;
  existing?: QuotaDefaultLimit;
  takenDimensions?: readonly string[];
  initialDimension?: string;
  dimensions?: readonly QuotaDimensionInfo[];
}

interface QuotaDefaultLimitValues {
  dimension: string;
  value?: bigint;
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
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const createDefault = useCreateResource(QuotaDefaultLimits, { invalidate: [QuotaUsage] });
  const updateDefault = useUpdateResource(QuotaDefaultLimits, { invalidate: [QuotaUsage] });
  const deleteDefault = useDeleteResource(QuotaDefaultLimits, { invalidate: [QuotaUsage] });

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
            'duplicate',
            t(
              'This dimension already has a default limit. Edit that limit instead of creating another.',
            ),
            (value) => !!existing || !value || !takenDimensions.includes(value),
          ),
        value: bigIntSchema(t, 0n).required(t('Enter a limit')),
      }),
    [enabledServices, existing, t, takenDimensions],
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
      aria-labelledby="quota-default-dialog-title"
    >
      <Formik<QuotaDefaultLimitValues>
        key={`${isOpen ? 'open' : 'closed'}-${existing?.id ?? 'new'}-${initialDimension ?? ''}`}
        initialValues={{
          dimension: existing?.spec?.dimension ?? initialDimension ?? '',
          value: existing?.spec?.value,
        }}
        validationSchema={validationSchema}
        validateOnMount
        enableReinitialize
        onSubmit={async (values, helpers) => {
          helpers.setStatus(undefined);
          try {
            if (values.value === 0n) {
              // 0 means no default; clearing keeps one meaning instead of
              // storing a zero default that reads differently from an absent one.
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
                  spec: { dimension: values.dimension, value: values.value ?? 0n },
                },
                updateMask: { paths: ['spec.value'] },
                lock: true,
              });
            } else {
              await createDefault.mutateAsync({
                object: {
                  metadata: { name: quotaResourceName(values.dimension) },
                  spec: { dimension: values.dimension, value: values.value ?? 0n },
                },
              });
            }
            addToast({
              title: existing ? t('Default limit updated') : t('Default limit created'),
              variant: 'success',
            });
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
                title={existing ? t('Edit default limit') : t('Set default limit')}
                labelId="quota-default-dialog-title"
              />
              <ModalBody>
                <Stack hasGutter>
                  {status ? (
                    <StackItem>
                      <Alert
                        variant="danger"
                        isInline
                        title={t('Failed to save the default limit')}
                      >
                        {status}
                      </Alert>
                    </StackItem>
                  ) : null}
                  <StackItem>
                    <OsacForm>
                      <TypeaheadField
                        name="dimension"
                        label={t('Dimension')}
                        fieldId="quota-default-dimension"
                        options={dimensionOptions}
                        isDisabled={!!existing}
                      />
                      <BigIntField
                        name="value"
                        label={
                          info
                            ? t('Default limit ({{unit}})', { unit: info.unit })
                            : t('Default limit')
                        }
                        fieldId="quota-default-value"
                        isRequired
                        placeholder="0"
                        helperText={
                          values.value === 0n
                            ? t('A value of 0 clears the default, so the dimension has limit 0.')
                            : undefined
                        }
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
                  {existing ? t('Save') : t('Create')}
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

export default QuotaDefaultLimitDialog;
