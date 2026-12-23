import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import { escapeCelStringLiteral } from '@osac/ui-components/api/cel';
import { severityInFilter } from '@osac/ui-components/components/Notification/notifications';

import {
  INITIAL_VALUES,
  type SubscriptionCategory,
  type SubscriptionResourceType,
  type SubscriptionWizardValues,
} from './types';

type SelectableSeverity =
  | NotificationSeverity.INFO
  | NotificationSeverity.WARNING
  | NotificationSeverity.CRITICAL;

export const selectedSeverities = (values: SubscriptionWizardValues): SelectableSeverity[] => {
  const severities: SelectableSeverity[] = [];
  if (values.severityInfo) {
    severities.push(NotificationSeverity.INFO);
  }
  if (values.severityWarning) {
    severities.push(NotificationSeverity.WARNING);
  }
  if (values.severityCritical) {
    severities.push(NotificationSeverity.CRITICAL);
  }
  return severities;
};

const RESOURCE_TYPE_TO_CATEGORY: Record<SubscriptionResourceType, SubscriptionCategory> = {
  compute_instance: 'vmaas',
  bare_metal_instance: 'bmaas',
  cluster: 'caas',
};

/**
 * Category filters match every object of the flow. The CEL match environment
 * has no `has()` macro and unset oneof arms read as zero values, so "any
 * object of this type" is expressed as a non-empty id. The paths address the
 * oneof arms directly, which the typed builder cannot express.
 */
const CATEGORY_OBJECT_FILTER: Record<SubscriptionCategory, string> = {
  vmaas: 'this.spec.object.compute_instance.id != ""',
  bmaas: 'this.spec.object.bare_metal_instance.id != ""',
  caas: 'this.spec.object.cluster.id != ""',
};

const resourceObjectFilter = (resourceType: SubscriptionResourceType, id: string): string =>
  `this.spec.object.${resourceType}.id == "${escapeCelStringLiteral(id)}"`;

/**
 * Composes the filter the server stores on the subscription. Category mode
 * matches every object of the chosen flow, resource mode matches one object
 * id, and custom mode passes the expression through verbatim. The schema
 * guarantees the mode's own inputs before this is called, so a missing input
 * is a bug in the wizard, not a state to paper over.
 */
export const composeSubscriptionFilter = (values: SubscriptionWizardValues): string => {
  if (values.mode === 'custom') {
    const advanced = values.advancedFilter?.trim();
    if (!advanced) {
      throw new Error('composeSubscriptionFilter called with an empty custom expression');
    }
    return advanced;
  }
  const severities = selectedSeverities(values);
  const severityClause = severities.length > 0 ? severityInFilter(severities) : undefined;
  if (values.mode === 'category') {
    if (values.category === undefined) {
      throw new Error('composeSubscriptionFilter called without a category');
    }
    const object = CATEGORY_OBJECT_FILTER[values.category];
    return severityClause ? `${object} && ${severityClause}` : object;
  }
  if (values.resourceType === undefined || !values.resourceId) {
    throw new Error('composeSubscriptionFilter called without a resource');
  }
  const object = resourceObjectFilter(values.resourceType, values.resourceId);
  return severityClause ? `${object} && ${severityClause}` : object;
};

const CATEGORY_LABEL: Record<SubscriptionCategory, (t: TFunction) => string> = {
  vmaas: (t) => t('Virtual machines'),
  bmaas: (t) => t('Bare metal instances'),
  caas: (t) => t('Clusters'),
};

const RESOURCE_TYPE_LABEL: Record<SubscriptionResourceType, (t: TFunction) => string> = {
  compute_instance: (t) => t('Virtual machine'),
  bare_metal_instance: (t) => t('Bare metal instance'),
  cluster: (t) => t('Cluster'),
};

const SEVERITY_LABEL: Record<SelectableSeverity, (t: TFunction) => string> = {
  [NotificationSeverity.INFO]: (t) => t('Info'),
  [NotificationSeverity.WARNING]: (t) => t('Warning'),
  [NotificationSeverity.CRITICAL]: (t) => t('Critical'),
};

const severityPhrase = (values: SubscriptionWizardValues, t: TFunction): string => {
  const severities = selectedSeverities(values);
  if (severities.length === 0 || severities.length === 3) {
    return t('all severities');
  }
  if (severities.length === 1 && severities[0] === NotificationSeverity.CRITICAL) {
    return t('failed only');
  }
  if (severities.length === 1 && severities[0] === NotificationSeverity.WARNING) {
    return t('warnings only');
  }
  if (severities.length === 1 && severities[0] === NotificationSeverity.INFO) {
    return t('state changes only');
  }
  return severities.map((severity) => SEVERITY_LABEL[severity](t)).join(', ');
};

/** One human-readable line describing what a preference matches. */
export const subscriptionSummary = (values: SubscriptionWizardValues, t: TFunction): string => {
  if (values.mode === 'custom') {
    return t('Custom expression');
  }
  if (values.mode === 'category') {
    const category = values.category ?? 'vmaas';
    return `${CATEGORY_LABEL[category](t)} — ${severityPhrase(values, t)}`;
  }
  const resourceType = values.resourceType ?? 'cluster';
  return `${RESOURCE_TYPE_LABEL[resourceType](t)} ${values.resourceId ?? ''} — ${severityPhrase(values, t)}`;
};

const unescapeCelStringLiteral = (value: string): string =>
  value.replace(/\\(\\|"|r|n)/g, (_match, character: string) => {
    if (character === '\\') {
      return '\\';
    }
    if (character === '"') {
      return '"';
    }
    if (character === 'r') {
      return '\r';
    }
    return '\n';
  });

const CATEGORY_FILTER_PATTERN =
  /^this\.spec\.object\.(compute_instance|bare_metal_instance|cluster)\.id != ""(?: && this\.spec\.severity in \[([\d, ]*)\])?$/;

const RESOURCE_FILTER_PATTERN =
  /^this\.spec\.object\.(compute_instance|bare_metal_instance|cluster)\.id == "((?:\\.|[^"\\])*)"(?: && this\.spec\.severity in \[([\d, ]*)\])?$/;

const severitiesFromCelList = (
  list: string | undefined,
):
  | Pick<SubscriptionWizardValues, 'severityInfo' | 'severityWarning' | 'severityCritical'>
  | undefined => {
  if (list === undefined) {
    return { severityInfo: false, severityWarning: false, severityCritical: false };
  }
  const values = list
    .split(',')
    .map((value) => Number(value.trim()))
    .filter((value) => !Number.isNaN(value));
  if (values.length === 0) {
    return undefined;
  }
  const severities = {
    severityInfo: values.includes(NotificationSeverity.INFO),
    severityWarning: values.includes(NotificationSeverity.WARNING),
    severityCritical: values.includes(NotificationSeverity.CRITICAL),
  };
  // A list with anything but the three known severities is not a filter this
  // wizard composed; report it as unparsable rather than silently altering it.
  const known = [
    NotificationSeverity.INFO,
    NotificationSeverity.WARNING,
    NotificationSeverity.CRITICAL,
  ];
  if (values.some((value) => !known.includes(value))) {
    return undefined;
  }
  return severities;
};

/**
 * Rebuilds wizard values from a stored subscription filter. Filters the
 * wizard composed round-trip exactly; anything else reads as a custom
 * expression so hand-written or legacy CEL is never altered.
 */
export const subscriptionValuesFromFilter = (filter: string): SubscriptionWizardValues => {
  const category = CATEGORY_FILTER_PATTERN.exec(filter);
  if (category) {
    const severities = severitiesFromCelList(category[2]);
    if (severities) {
      return {
        ...INITIAL_VALUES,
        mode: 'category',
        category: RESOURCE_TYPE_TO_CATEGORY[category[1] as SubscriptionResourceType],
        ...severities,
      };
    }
  }
  const resource = RESOURCE_FILTER_PATTERN.exec(filter);
  if (resource) {
    const severities = severitiesFromCelList(resource[3]);
    if (severities) {
      return {
        ...INITIAL_VALUES,
        mode: 'resource',
        resourceType: resource[1] as SubscriptionResourceType,
        resourceId: unescapeCelStringLiteral(resource[2]),
        ...severities,
      };
    }
  }
  return { ...INITIAL_VALUES, mode: 'custom', advancedFilter: filter };
};

/** Click-to-insert CEL templates for the custom expression mode. */
export const CEL_EXAMPLE_TEMPLATES: readonly string[] = [
  'this.spec.severity in [2, 3]',
  'this.spec.title.contains("quota")',
  'this.spec.object.compute_instance.id == "vm-123"',
] as const;

/** One row of the custom expression cheat sheet. */
export interface CelFieldDoc {
  field: string;
  description: string;
}

/** The fields a subscription filter can address, for the custom mode cheat sheet. */
export const celFieldReference = (t: TFunction): CelFieldDoc[] => [
  { field: 'this.spec.kind', description: t('The notification kind.') },
  { field: 'this.spec.severity', description: t('The severity level.') },
  { field: 'this.spec.type', description: t('The event type.') },
  { field: 'this.spec.source', description: t('The producer that sent the notification.') },
  { field: 'this.spec.title', description: t('The notification title.') },
  {
    field: 'this.spec.object.compute_instance.id',
    description: t('The virtual machine id.'),
  },
  {
    field: 'this.spec.object.bare_metal_instance.id',
    description: t('The bare metal instance id.'),
  },
  { field: 'this.spec.object.cluster.id', description: t('The cluster id.') },
  {
    field: 'this.spec.details.<key>',
    description: t('Producer-specific values, addressed by key.'),
  },
];
