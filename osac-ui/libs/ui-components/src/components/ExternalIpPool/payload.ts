import { IPFamily } from '@osac/types/private';

import { SHARED_TENANT } from './utils';
import type { ExternalIpPoolFormValues } from './values';

export const toCreateRequest = (values: ExternalIpPoolFormValues) => ({
  object: {
    metadata: {
      name: values.metadata.name,
      tenant: SHARED_TENANT,
    },
    spec: {
      ipFamily: IPFamily.IP_FAMILY_IPV4,
      cidrs: values.cidrs,
    },
  },
});
