import { useState } from 'react';
import {
  Alert,
  Content,
  ExpandableSection,
  FormGroup,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { useField, useFormikContext } from 'formik';

import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import { CheckboxField } from '@osac/ui-components/components/Form/CheckboxField';
import { useFieldValidation } from '@osac/ui-components/components/Form/FieldValidationContext';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { SubscriptionWizardValues } from './types';

const MatchRequirementError = () => {
  const { errors } = useFormikContext<SubscriptionWizardValues & { match?: string }>();
  const { showErrors } = useFieldValidation();
  const message = errors.match;
  if (!showErrors || !message) {
    return null;
  }
  return <Alert variant="danger" isInline title={message} />;
};

const MatchStep = () => {
  const { t } = useTranslation();
  const [{ value: advancedFilter }] = useField<string>('advancedFilter');
  const [isAdvancedOpen, setIsAdvancedOpen] = useState(Boolean(advancedFilter));

  return (
    <Stack hasGutter>
      <StackItem>
        <Content component="p">{t('Choose what you want to hear about.')}</Content>
      </StackItem>
      <StackItem>
        <OsacForm>
          <FormGroup label={t('Event types')} fieldId="subscription-kinds" role="group">
            <Stack hasGutter>
              <CheckboxField
                name="kindEvent"
                label={t('Event')}
                fieldId="subscription-kind-event"
              />
              <CheckboxField
                name="kindQuota"
                label={t('Quota')}
                fieldId="subscription-kind-quota"
              />
              <CheckboxField
                name="kindMeter"
                label={t('Meter')}
                fieldId="subscription-kind-meter"
              />
              <CheckboxField
                name="kindBilling"
                label={t('Billing')}
                fieldId="subscription-kind-billing"
              />
            </Stack>
          </FormGroup>
          <FormGroup label={t('Severity')} fieldId="subscription-severities" role="group">
            <Stack hasGutter>
              <CheckboxField
                name="severityInfo"
                label={t('Info')}
                fieldId="subscription-severity-info"
              />
              <CheckboxField
                name="severityWarning"
                label={t('Warning')}
                fieldId="subscription-severity-warning"
              />
              <CheckboxField
                name="severityCritical"
                label={t('Critical')}
                fieldId="subscription-severity-critical"
              />
            </Stack>
          </FormGroup>
          <MatchRequirementError />
          <ExpandableSection
            isExpanded={isAdvancedOpen}
            onToggle={(_event, expanded) => setIsAdvancedOpen(expanded)}
            toggleText={t('Advanced filter (CEL) — overrides the severity selection')}
            toggleWrapper="h3"
          >
            <TextAreaField
              name="advancedFilter"
              label={t('Filter (CEL)')}
              fieldId="subscription-advanced-filter"
              rows={4}
              helperText={t(
                'CEL expression over a notification, for example this.spec.severity in [2, 3].',
              )}
            />
          </ExpandableSection>
        </OsacForm>
      </StackItem>
    </Stack>
  );
};

export default MatchStep;
