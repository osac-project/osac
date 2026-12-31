import { type ComputeInstance, ComputeInstances } from '@osac/types';

import {
  INSTANCE_TYPE_UPDATE_MASK,
  instanceTypeUpdateSuccessTitle,
  instanceTypeUpdateWarningsDescription,
  isStoppedVm,
} from './instanceTypeUpdateToast';
import { useUpdateResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { useToast } from '../Toast/useToast';

export const useUpdateVmInstanceType = () => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const updateVm = useUpdateResource(ComputeInstances);

  // The server resolves a tenant-omitted reference in the owner's tenant, so a
  // shared instance type must be referenced with its tenant explicitly or the
  // update is rejected with "reference must belong to the selected tenant"
  // (OSAC-9772).
  const updateInstanceType = async (
    vm: ComputeInstance,
    instanceTypeId: string,
    instanceTypeLabel: string,
    instanceTypeTenant?: string,
  ): Promise<void> => {
    const tenant = instanceTypeTenant?.trim();
    const response = await updateVm.mutateAsync({
      object: {
        id: vm.id,
        spec: {
          instanceType: {
            id: instanceTypeId,
            ...(tenant ? { tenant } : {}),
          },
        },
      },
      updateMask: { paths: [...INSTANCE_TYPE_UPDATE_MASK] },
    });

    addToast({
      variant: 'success',
      title: instanceTypeUpdateSuccessTitle(t, instanceTypeLabel, isStoppedVm(vm)),
      description: instanceTypeUpdateWarningsDescription(response.warnings) || undefined,
    });
  };

  return { updateInstanceType };
};
