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

import type { QuotaThreshold } from '@osac/types';
import IntegerField from '@osac/ui-components/components/Form/base/IntegerField';
import TypeaheadField from '@osac/ui-components/components/Form/base/TypeaheadField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';
import { intSchema } from '@osac/ui-components/validation/number';

import {
  describeQuotaDimension,
  filterQuotaDimensions,
  isQuotaDimensionEnabled,
} from '../utils/quotaDimensions';
import { useSaveTenantThreshold } from '../utils/useSaveTenantThreshold';

interface QuotaThresholdDialogProps {
  isOpen: boolean;
  onClose: () => void;
  tenant: string;
  existing?: QuotaThreshold;
  initialDimension?: string;
  takenDimensions?: readonly string[];
  suggestedDimensions?: readonly string[];
}

interface QuotaThresholdValues {
  dimension: string;
  percent?: number;
}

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
  const { enabledServices } = useSession();
  const { addToast } = useToast();
  const { save: saveThreshold, isSaving } = useSaveTenantThreshold();

  const options = useMemo(() => {
    const ids = new Set(suggestedDimensions);
    if (existing?.spec?.dimension) {
      ids.add(existing.spec.dimension);
    }
    return filterQuotaDimensions([...ids].map(describeQuotaDimension), enabledServices).sort(
      (left, right) => left.label.localeCompare(right.label),
    );
  }, [enabledServices, existing, suggestedDimensions]);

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
              'This dimension already has a warning threshold. Edit that threshold instead of creating another.',
            ),
            (value) => !!existing || !value || !takenDimensions.includes(value),
          )
          .test(
            'limit',
            t(
              'This dimension has no limit yet. The provider must set a default or override before a threshold can watch it.',
            ),
            (value) => !!existing || !value || suggestedDimensions.includes(value),
          ),
        percent: intSchema(t, 1, 100).required(t('Enter a percentage')),
      }),
    [enabledServices, existing, suggestedDimensions, t, takenDimensions],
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
      aria-labelledby="quota-threshold-dialog-title"
    >
      <Formik<QuotaThresholdValues>
        key={`${isOpen ? 'open' : 'closed'}-${existing?.id ?? 'new'}-${initialDimension ?? ''}`}
        initialValues={{
          dimension: existing?.spec?.dimension ?? initialDimension ?? '',
          percent: existing?.spec?.percent,
        }}
        validationSchema={validationSchema}
        validateOnMount
        enableReinitialize
        onSubmit={async (values, helpers) => {
          helpers.setStatus(undefined);
          try {
            await saveThreshold({
              tenant,
              dimension: values.dimension,
              percent: values.percent ?? 0,
              existing,
            });
            addToast({
              title: existing ? t('Warning threshold updated') : t('Warning threshold created'),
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
                title={existing ? t('Edit warning threshold') : t('Set warning threshold')}
                labelId="quota-threshold-dialog-title"
              />
              <ModalBody>
                <Stack hasGutter>
                  {status ? (
                    <StackItem>
                      <Alert variant="danger" isInline title={t('Failed to save the threshold')}>
                        {status}
                      </Alert>
                    </StackItem>
                  ) : null}
                  <StackItem>
                    <OsacForm>
                      <TypeaheadField
                        name="dimension"
                        label={t('Dimension')}
                        fieldId="quota-threshold-dimension"
                        options={dimensionOptions}
                        isDisabled={!!existing}
                      />
                      <IntegerField
                        name="percent"
                        label={info ? t('Warning at (% of limit)') : t('Warning percent')}
                        fieldId="quota-threshold-percent"
                        isRequired
                        placeholder="80"
                      />
                    </OsacForm>
                  </StackItem>
                </Stack>
              </ModalBody>
              <ModalFooter>
                <Button
                  variant="primary"
                  onClick={() => void submitForm()}
                  isDisabled={!isValid || isSubmitting || isSaving}
                  isLoading={isSubmitting || isSaving}
                >
                  {existing ? t('Save') : t('Create')}
                </Button>
                <Button variant="link" onClick={onClose} isDisabled={isSubmitting || isSaving}>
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

export default QuotaThresholdDialog;
