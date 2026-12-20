import type { ReactNode } from 'react';
import { useFormikContext } from 'formik';

import type { GuestOSFamily } from '@osac/types';

import type { ComputeInstanceWizardValues } from './fields';
import { useVmImageMetadata } from './useVmImageMetadata';

interface Props {
  previousFamily: GuestOSFamily | undefined;
  onFamilyResolved: (family: GuestOSFamily) => void;
  children: (metadata: ReturnType<typeof useVmImageMetadata>) => ReactNode;
}

// Resolve the selected image even when Configuration or Access is not mounted.
const VmImageMetadata = ({ previousFamily, onFamilyResolved, children }: Props) => {
  const formik = useFormikContext<ComputeInstanceWizardValues>();
  const metadata = useVmImageMetadata({ ...formik, previousFamily, onFamilyResolved });
  return children(metadata);
};

export default VmImageMetadata;
