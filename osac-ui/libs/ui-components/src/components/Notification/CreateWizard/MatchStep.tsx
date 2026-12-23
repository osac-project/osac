import {
  Button,
  DescriptionList,
  DescriptionListDescription,
  DescriptionListGroup,
  DescriptionListTerm,
  ExpandableSection,
  FormGroup,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { useField } from 'formik';

import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import TextField from '@osac/ui-components/components/Form/base/TextField';
import { CheckboxField } from '@osac/ui-components/components/Form/CheckboxField';
import { RadioButtonField } from '@osac/ui-components/components/Form/RadioButtonField';
import { SelectField } from '@osac/ui-components/components/Form/SelectField';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import type { SubscriptionMode } from './types';
import { CEL_EXAMPLE_TEMPLATES, celFieldReference } from './utils';

/** Click-to-insert CEL templates for the custom expression mode. */
const CelExamples = () => {
  const { t } = useTranslation();
  const [, , helpers] = useField<string>('advancedFilter');

  return (
    <ExpandableSection toggleText={t('Examples')}>
      <Stack>
        {CEL_EXAMPLE_TEMPLATES.map((template) => (
          <StackItem key={template}>
            <Button variant="link" isInline onClick={() => void helpers.setValue(template, true)}>
              <code>{template}</code>
            </Button>
          </StackItem>
        ))}
      </Stack>
    </ExpandableSection>
  );
};

/** The fields a filter can address, rendered from the static list in utils. */
const CelFieldReference = () => {
  const { t } = useTranslation();

  return (
    <ExpandableSection toggleText={t('Fields you can match')}>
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
    </ExpandableSection>
  );
};

const MatchStep = () => {
  const { t } = useTranslation();
  const [{ value: mode }] = useField<SubscriptionMode>('mode');

  const categoryOptions = [
    { value: 'vmaas', label: t('Virtual machines') },
    { value: 'bmaas', label: t('Bare metal instances') },
    { value: 'caas', label: t('Clusters') },
  ];
  const resourceTypeOptions = [
    { value: 'compute_instance', label: t('Virtual machine') },
    { value: 'bare_metal_instance', label: t('Bare metal instance') },
    { value: 'cluster', label: t('Cluster') },
  ];

  return (
    <Stack hasGutter>
      <StackItem>
        {/* No intro copy: the three modes below are the whole question. */}
        <RadioButtonField
          name="mode"
          label={t('Match')}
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
            options={categoryOptions}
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
              options={resourceTypeOptions}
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
          <Stack hasGutter>
            <StackItem>
              <TextAreaField
                name="advancedFilter"
                label={t('Custom expression (CEL)')}
                fieldId="subscription-advanced-filter"
                rows={4}
              />
            </StackItem>
            <StackItem>
              <CelExamples />
            </StackItem>
            <StackItem>
              <CelFieldReference />
            </StackItem>
          </Stack>
        ) : null}
        {mode !== 'custom' ? (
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
        ) : null}
      </StackItem>
    </Stack>
  );
};

export default MatchStep;
