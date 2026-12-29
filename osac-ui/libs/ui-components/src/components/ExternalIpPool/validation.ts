import type { TFunction } from 'i18next';
import * as Yup from 'yup';

import { buildCidrSchema } from '@osac/ui-components/validation/cidr-validation';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

export const getExternalIpPoolSchema = (t: TFunction) =>
  Yup.object({
    metadata: Yup.object({
      name: resourceNameSchema(t),
    }),
    cidrs: Yup.array()
      .of(buildCidrSchema(t, 'ipv4').required(t('CIDR is required')))
      .length(1, t('Exactly one CIDR is required')),
  });
