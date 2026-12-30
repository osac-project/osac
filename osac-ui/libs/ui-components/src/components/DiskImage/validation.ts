import { TFunction } from 'i18next';
import * as Yup from 'yup';

import { INT32_MAX } from '@osac/ui-components/validation/number';
import { resourceNameSchema } from '@osac/ui-components/validation/resource-name';

export const getDiskImageCreateSchema = (t: TFunction) =>
  Yup.object({
    metadata: Yup.object({
      name: resourceNameSchema(t),
    }),
    spec: Yup.object({
      sourceRef: Yup.string().required(t('Source reference is required')),
      guestOsFamily: Yup.number().required(),
      architecture: Yup.array()
        .of(Yup.number().required())
        .min(1, t('Select at least one architecture'))
        .required(t('Select at least one architecture')),
      minimumBootVolumeSizeGib: Yup.string().test(
        'boot-volume-size',
        t('Enter a whole number from 1 to {{max}} GiB.', { max: INT32_MAX }),
        (value) => {
          if (!value) {
            return true;
          }
          const size = Number(value);
          return /^\d+$/.test(value) && size >= 1 && size <= INT32_MAX;
        },
      ),
    }),
  });
