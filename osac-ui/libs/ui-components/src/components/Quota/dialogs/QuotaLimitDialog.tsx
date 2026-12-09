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

import { type QuotaLimit, QuotaLimits, QuotaScope, QuotaUsage } from '@osac/types';
import { useCreateResource, useUpdateResource } from '@osac/ui-components/api/use-resource';
import BigIntField from '@osac/ui-components/components/Form/base/BigIntField';
import TypeaheadField from '@osac/ui-components/components/Form/base/TypeaheadField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { bigIntSchema } from '@osac/ui-components/validation/number';

import type { QuotaDimensionCeiling, QuotaDimensionInfo } from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaResourceName,
} from '../utils/quotaDimensions';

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

interface QuotaLimitValues {
  dimension: string;
  value?: bigint;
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
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const createLimit = useCreateResource(QuotaLimits, { invalidate: [QuotaUsage] });
  const updateLimit = useUpdateResource(QuotaLimits, { invalidate: [QuotaUsage] });
  const projectScope = scope === QuotaScope.PROJECT && project !== '';

  const options = useMemo(() => {
    const ids = new Set([
      ...suggestedDimensions,
      ...(projectScope ? [] : (catalog ?? quotaDimensionCatalog()).map((entry) => entry.id)),
    ]);
    return filterQuotaDimensions([...ids].map(describeQuotaDimension), enabledServices).sort(
      (left, right) => left.label.localeCompare(right.label),
    );
  }, [catalog, enabledServices, projectScope, suggestedDimensions]);

  const initialValues: QuotaLimitValues = {
    dimension: existing?.spec?.dimension ?? initialDimension ?? '',
    value: existing?.spec?.value,
  };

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
              'This dimension already has a limit in this scope. Edit that limit instead of creating another.',
            ),
            (value) => !!existing || !value || !takenDimensions.includes(value),
          )
          .test(
            'ceiling',
            t(
              'This dimension has no ceiling yet. The provider must set a default or override before this project limit can take effect.',
            ),
            (value) =>
              !projectScope ||
              !value ||
              maxDimensions?.some((entry) => entry.dimension === value) === true,
          )
          .test(
            'ceiling-value',
            t('The limit cannot exceed the current ceiling.'),
            function (this: { parent: QuotaLimitValues }, value) {
              const max = maxDimensions?.find((entry) => entry.dimension === value)?.limit;
              const limit = this.parent.value;
              return limit === undefined || max === undefined || limit <= max;
            },
          ),
        value: bigIntSchema(t, 0n).required(t('Enter a limit')),
      }),
    [enabledServices, existing, maxDimensions, projectScope, t, takenDimensions],
  );

  const closeIfIdle = (isSubmitting: boolean) => {
    if (!isSubmitting) {
      onClose();
    }
  };

  const dimensionOptions = useMemo(
    () =>
      options.map((option) => ({ value: option.id, label: `${option.label} (${option.unit})` })),
    [options],
  );

  return (
    <Modal
      variant={ModalVariant.small}
      isOpen={isOpen}
      onClose={() => onClose()}
      aria-labelledby="quota-limit-dialog-title"
    >
      <Formik
        key={`${isOpen ? 'open' : 'closed'}-${existing?.id ?? 'new'}-${initialDimension ?? ''}`}
        initialValues={initialValues}
        validationSchema={validationSchema}
        validateOnMount
        enableReinitialize
        onSubmit={async (values, helpers) => {
          helpers.setStatus(undefined);
          try {
            if (existing) {
              await updateLimit.mutateAsync({
                object: {
                  id: existing.id,
                  metadata: {
                    name: existing.metadata?.name ?? quotaResourceName(values.dimension),
                    tenant,
                    project,
                    version: existing.metadata?.version,
                  },
                  spec: { dimension: values.dimension, value: values.value ?? 0n },
                },
                updateMask: { paths: ['spec.value'] },
                lock: true,
              });
            } else {
              await createLimit.mutateAsync({
                object: {
                  metadata: { name: quotaResourceName(values.dimension), tenant, project },
                  spec: {
                    dimension: values.dimension,
                    value: values.value ?? 0n,
                    scope,
                  },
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
            helpers.setStatus(getErrorMessage(caught));
          } finally {
            helpers.setSubmitting(false);
          }
        }}
      >
        {({ values, status, isSubmitting, isValid, submitForm }) => {
          const selectedInfo = values.dimension
            ? describeQuotaDimension(values.dimension)
            : undefined;
          const maxValue = maxDimensions?.find(
            (entry) => entry.dimension === values.dimension,
          )?.limit;
          return (
            <>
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
                  {status ? (
                    <StackItem>
                      <Alert variant="danger" isInline title={t('Failed to save the quota limit')}>
                        {status}
                      </Alert>
                    </StackItem>
                  ) : null}
                  <StackItem>
                    <OsacForm>
                      <TypeaheadField
                        name="dimension"
                        label={t('Dimension')}
                        fieldId="quota-dimension"
                        options={dimensionOptions}
                        isDisabled={!!existing}
                      />
                      <BigIntField
                        name="value"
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
                        placeholder="0"
                        helperText={
                          maxValue !== undefined && selectedInfo
                            ? t('Maximum {{max}} {{unit}} allowed by the current ceiling.', {
                                max: maxValue.toString(),
                                unit: selectedInfo.unit,
                              })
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
                <Button
                  variant="link"
                  onClick={() => closeIfIdle(isSubmitting)}
                  isDisabled={isSubmitting}
                >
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

export default QuotaLimitDialog;
