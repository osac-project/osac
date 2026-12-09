import { QuotaScope, type QuotaThreshold, QuotaThresholds } from '@osac/types';
import { useCreateResource, useUpdateResource } from '@osac/ui-components/api/use-resource';

import { quotaResourceName } from './quotaDimensions';

interface SaveTenantThresholdInput {
  tenant: string;
  dimension: string;
  percent: number;
  existing?: QuotaThreshold;
}

/** One create/update path for tenant thresholds, shared by the dialog and bulk apply. */
export const useSaveTenantThreshold = () => {
  const create = useCreateResource(QuotaThresholds);
  const update = useUpdateResource(QuotaThresholds);
  const save = async ({ tenant, dimension, percent, existing }: SaveTenantThresholdInput) => {
    if (existing) {
      await update.mutateAsync({
        object: {
          id: existing.id,
          metadata: {
            name: existing.metadata?.name ?? quotaResourceName(dimension),
            tenant,
            project: '',
            version: existing.metadata?.version,
          },
          spec: { dimension, percent, scope: QuotaScope.TENANT },
        },
        updateMask: { paths: ['spec.percent'] },
        lock: true,
      });
      return;
    }
    await create.mutateAsync({
      object: {
        metadata: { name: quotaResourceName(dimension), tenant, project: '' },
        spec: { dimension, percent, scope: QuotaScope.TENANT },
      },
    });
  };
  return { save, isSaving: create.isPending || update.isPending };
};
