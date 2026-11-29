import { useEffect } from 'react';
import { useFormikContext } from 'formik';

import { BareMetalInstanceTypes } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';

import type { BareMetalInstanceWizardValues } from './fields';

/**
 * Resolves the effective BareMetalInstanceType from catalog defaults and the user's
 * Configuration choice, then copies CPU architecture into Formik for disk image checks.
 * UI-only; not sent on create.
 */
export const useLoadBareMetalEffectiveTypeArchitecture = () => {
  const { values, setFieldValue } = useFormikContext<BareMetalInstanceWizardValues>();
  const instanceTypeName = values.spec.instanceType.value;
  const { data: typeListResponse } = useListResource(BareMetalInstanceTypes);

  const effectiveType = typeListResponse?.items?.find(
    (instanceType) => instanceType.metadata?.name === instanceTypeName,
  );
  const instanceTypeArchitecture = instanceTypeName
    ? (effectiveType?.spec?.hardware?.cpu?.architecture ?? '')
    : '';

  useEffect(() => {
    if (values.instanceTypeArchitecture !== instanceTypeArchitecture) {
      void setFieldValue('instanceTypeArchitecture', instanceTypeArchitecture, false);
    }
  }, [instanceTypeArchitecture, setFieldValue, values.instanceTypeArchitecture]);
};
