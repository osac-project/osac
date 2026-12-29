import {
  Button,
  Checkbox,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  Divider,
  ExpandableSection,
  FormGroup,
  FormGroupLabelHelp,
  Popover,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { useField } from 'formik';

import { NotificationSeverity } from '@osac/types';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { RadioButtonField } from '@osac/ui-components/components/Form/RadioButtonField';
import { SelectField } from '@osac/ui-components/components/Form/SelectField';
import {
  selectableSeverities,
  severityText,
} from '@osac/ui-components/components/Notification/inbox/SeverityLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { SubscriptionMode } from './types';
import { subscriptionCategoryOptions, subscriptionResourceTypeOptions } from './types';
import { CEL_EXAMPLE_TEMPLATES, celFieldReference } from './utils';

/** One expandable with the CEL examples and the field reference. */
const CelCheatSheet = () => {
  const { t } = useTranslation();
  const [, , helpers] = useField<string>('advancedFilter');

  return (
    <ExpandableSection toggleText={t('CEL cheat sheet')}>
      <Stack hasGutter>
        <StackItem>
          <strong>{t('Examples')}</strong>
          <Stack hasGutter={false}>
            {CEL_EXAMPLE_TEMPLATES.map((template) => (
              <StackItem key={template}>
                <Button
                  variant="link"
                  isInline
                  onClick={() => void helpers.setValue(template, true)}
                >
                  <code>{template}</code>
                </Button>
              </StackItem>
            ))}
          </Stack>
        </StackItem>
        <Divider />
        <StackItem>
          <strong>{t('Fields you can match')}</strong>
          <DescriptionList isCompact>
            {celFieldReference(t).map((entry) => (
              <DescriptionListGroup key={entry.field}>
                <DescriptionListTerm>
                  <code>{entry.field}</code>
                </DescriptionListTerm>
                <DescriptionListDescription>{entry.description}</DescriptionListDescription>
              </DescriptionListGroup>
            ))}
          </DescriptionList>
        </StackItem>
      </Stack>
    </ExpandableSection>
  );
};

/** Help popover for the custom CEL expression; the expandables carry the examples. */
const CelHelp = () => {
  const { t } = useTranslation();

  return (
    <Popover
      aria-label={t('CEL filter syntax')}
      headerContent={t('Matching with CEL')}
      bodyContent={
        <Stack hasGutter>
          <StackItem>
            {t(
              'Fields start with this.spec — for example this.spec.title, this.spec.description, this.spec.severity, or this.spec.kind.',
            )}
          </StackItem>
          <StackItem>
            {t(
              'Compare with ==, !=, <, <=, >, and >=; match sets with in; match text with contains("lit"). Combine with && and ||.',
            )}
          </StackItem>
          <StackItem>
            {t('Example: this.spec.severity == 3 && this.spec.title.contains("quota")')}
          </StackItem>
          <StackItem>
            {t(
              'The server compiles the expression when the subscription is saved and rejects invalid ones with its own error.',
            )}{' '}
            <a href="https://github.com/google/cel-spec" target="_blank" rel="noreferrer">
              {t('CEL specification')}
            </a>
          </StackItem>
        </Stack>
      }
      position="right"
    >
      <FormGroupLabelHelp aria-label={t('More information for custom expressions')} />
    </Popover>
  );
};

/** Severity checkboxes over the shared severity vocabulary; empty means all. */
const SeverityCheckboxes = () => {
  const { t } = useTranslation();
  const [{ value: severities }, , helpers] = useField<NotificationSeverity[]>('severities');

  const toggleSeverity = (severity: NotificationSeverity, checked: boolean) => {
    const next = checked
      ? [...severities, severity]
      : severities.filter((value) => value !== severity);
    // Canonical order keeps the composed filter deterministic.
    next.sort((left, right) => left - right);
    void helpers.setValue(next);
  };

  return (
    <FormGroup label={t('Severity')} fieldId="subscription-severities" role="group">
      <Stack hasGutter>
        {selectableSeverities.map((severity) => (
          <Checkbox
            key={severity}
            id={`subscription-severity-${severity}`}
            name="severities"
            label={severityText(severity, t)}
            isChecked={severities.includes(severity)}
            onChange={(_event, checked) => toggleSeverity(severity, checked)}
          />
        ))}
      </Stack>
    </FormGroup>
  );
};

const MatchStep = () => {
  const { t } = useTranslation();
  const [{ value: mode }] = useField<SubscriptionMode>('mode');

  return (
    <OsacForm>
      {/* No intro copy: the three modes below are the whole question. */}
      <RadioButtonField
        name="mode"
        label={t('Applies to')}
        fieldId="subscription-mode"
        options={[
          { value: 'category', label: t('Category') },
          { value: 'resource', label: t('Specific resource') },
          { value: 'custom', label: t('Custom expression (CEL)') },
        ]}
      />
      {mode === 'category' ? (
        <SelectField
          name="category"
          label={t('Category')}
          fieldId="subscription-category"
          options={subscriptionCategoryOptions(t)}
          isRequired
          placeholder={t('Select a category')}
        />
      ) : null}
      {mode === 'resource' ? (
        <>
          <SelectField
            name="resourceType"
            label={t('Resource type')}
            fieldId="subscription-resource-type"
            options={subscriptionResourceTypeOptions(t)}
            isRequired
            placeholder={t('Select a resource type')}
          />
          <TextField
            name="resourceId"
            label={t('Resource ID')}
            fieldId="subscription-resource-id"
            isRequired
          />
        </>
      ) : null}
      {mode === 'custom' ? (
        <>
          <TextAreaField
            name="advancedFilter"
            label={t('Custom expression (CEL)')}
            fieldId="subscription-advanced-filter"
            rows={4}
            labelInfo={<CelHelp />}
          />
          <CelCheatSheet />
        </>
      ) : null}
      {mode !== 'custom' ? <SeverityCheckboxes /> : null}
    </OsacForm>
  );
};

export default MatchStep;
