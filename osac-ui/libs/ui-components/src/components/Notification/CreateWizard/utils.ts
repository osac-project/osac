import type { TFunction } from 'i18next';

import { NotificationSeverity } from '@osac/types';
import type { SubscriptionMatch } from '@osac/ui-components/components/Notification/notifications';
import {
  selectableSeverities,
  severityText,
} from '@osac/ui-components/components/Notification/inbox/SeverityLabel';

import { SUBSCRIPTION_RESOURCE_TYPES, type SubscriptionWizardValues } from './types';

/** Narrows form values into the match form; a missing pick is a bug and throws. */
export const subscriptionMatchFromValues = (
  values: SubscriptionWizardValues,
): SubscriptionMatch => {
  switch (values.mode) {
    case 'category':
      if (values.category === undefined) {
        throw new Error('subscription match is missing its category');
      }
      return { mode: 'category', category: values.category, severities: values.severities };
    case 'resource': {
      const resourceId = values.resourceId.trim();
      if (values.resourceType === undefined || !resourceId) {
        throw new Error('subscription match is missing its resource');
      }
      return {
        mode: 'resource',
        resourceType: values.resourceType,
        resourceId,
        severities: values.severities,
      };
    }
    default: {
      const expression = values.advancedFilter.trim();
      if (!expression) {
        throw new Error('subscription match is missing its expression');
      }
      return { mode: 'custom', expression };
    }
  }
};

const severityPhrase = (severities: readonly NotificationSeverity[], t: TFunction): string => {
  if (severities.length === 0 || severities.length === selectableSeverities.length) {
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
  return severities.map((severity) => severityText(severity, t)).join(', ');
};

export const subscriptionSummary = (match: SubscriptionMatch, t: TFunction): string => {
  switch (match.mode) {
    case 'category':
      return t('{{type}} — {{severity}}', {
        type: SUBSCRIPTION_RESOURCE_TYPES[match.category].categoryLabel(t),
        severity: severityPhrase(match.severities, t),
      });
    case 'resource':
      return t('{{type}} {{id}} — {{severity}}', {
        type: SUBSCRIPTION_RESOURCE_TYPES[match.resourceType].typeLabel(t),
        id: match.resourceId,
        severity: severityPhrase(match.severities, t),
      });
    case 'custom':
      return t('Custom expression');
  }
};

export const CEL_EXAMPLE_TEMPLATES: readonly string[] = [
  'this.spec.severity in [2, 3]',
  'this.spec.title.contains("quota")',
  'this.spec.object.compute_instance.id == "vm-123"',
] as const;

interface CelFieldDoc {
  field: string;
  description: string;
}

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
