import { useEffect } from 'react';
import { useField, useFormikContext } from 'formik';

import { BareMetalInstances, Clusters, ComputeInstances } from '@osac/types';
import CheckboxGroupField from '@osac/ui-components/components/Form/base/CheckboxGroupField';
import TextAreaField from '@osac/ui-components/components/Form/base/TextAreaField';
import OsacForm from '@osac/ui-components/components/Form/OsacForm';
import { RadioButtonField } from '@osac/ui-components/components/Form/RadioButtonField';
import { ResourceSelectField } from '@osac/ui-components/components/Form/ResourceSelectField';
import { SelectField } from '@osac/ui-components/components/Form/SelectField';
import {
  selectableSeverities,
  severityText,
} from '@osac/ui-components/components/Notification/inbox/SeverityLabel';
import type { SubscriptionResourceType } from '@osac/ui-components/components/Notification/notifications';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import CelCheatSheet from './CelCheatSheet';
import CelHelp from './CelHelp';
import type { SubscriptionMode } from './types';
import { subscriptionCategoryOptions, subscriptionResourceTypeOptions } from './types';

const RESOURCE_TYPE_SERVICES = {
  computeInstance: ComputeInstances,
  bareMetalInstance: BareMetalInstances,
  cluster: Clusters,
} as const;

const MatchStep = () => {
  const { t } = useTranslation();
  const [{ value: mode }] = useField<SubscriptionMode>('mode');
  const [{ value: resourceType }] = useField<SubscriptionResourceType | undefined>('resourceType');
  const { setFieldValue } = useFormikContext();

  // Picking a different resource type discards the previously picked resource.
  useEffect(() => {
    setFieldValue('resource', { id: '', name: '' }, false);
  }, [resourceType, setFieldValue]);

  return (
    <OsacForm>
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
          {resourceType ? (
            <ResourceSelectField
              key={resourceType}
              name="resource"
              label={t('Resource')}
              fieldId="subscription-resource"
              service={RESOURCE_TYPE_SERVICES[resourceType]}
              isRequired
              placeholder={t('Select a resource')}
              loadErrorTitle={t('Failed to load resources')}
            />
          ) : null}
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
      {mode !== 'custom' ? (
        <CheckboxGroupField
          name="severities"
          label={t('Severity')}
          fieldId="subscription-severities"
          options={selectableSeverities.map((severity) => ({
            value: severity,
            label: severityText(severity, t),
          }))}
          sort={(left, right) => left - right}
        />
      ) : null}
    </OsacForm>
  );
};

export default MatchStep;
