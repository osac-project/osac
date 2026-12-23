import { type MessageInitShape } from '@bufbuild/protobuf';

import { ComputeInstanceSchema, PriceEstimatesCreateRequestSchema } from '@osac/types';
import { ComputeInstanceRunStrategy } from '@osac/types';
import type { ComputeInstanceCatalogItem } from '@osac/types';

import { type ComputeInstanceWizardValues } from './fields';
import type { ResourceSelectValue } from '../../Form/resourceSelectValue';
import { getUserDataSourcePayload } from '../../ProvisioningWizard/fields/provisioningFieldValue';

export { createEmptyComputeInstanceValues } from './fields';

const tierField = (
  storageTier: ResourceSelectValue,
): { storageTier?: { id?: string; name?: string } } => {
  const id = storageTier?.id?.trim() ?? '';
  const name = storageTier?.name?.trim() ?? '';
  if (!id && !name) {
    return {};
  }
  return {
    storageTier: {
      ...(id ? { id } : {}),
      ...(name ? { name } : {}),
    },
  };
};

export const buildComputeInstanceCreatePayload = (
  values: ComputeInstanceWizardValues,
  catalogItem?: ComputeInstanceCatalogItem,
): MessageInitShape<typeof ComputeInstanceSchema> => {
  // The server resolves a tenant-omitted reference in the owner's tenant, so
  // launching a shared (global public) catalog item must carry the item's
  // tenant explicitly or the create is rejected with "reference must belong
  // to the selected tenant".
  const catalogItemTenant = catalogItem?.metadata?.tenant?.trim();
  const spec: MessageInitShape<typeof ComputeInstanceSchema>['spec'] = {
    catalogItem: {
      id: values.catalogItemReference.id,
      ...(catalogItemTenant ? { tenant: catalogItemTenant } : {}),
    },
  };

  if (catalogItem?.fields?.runStrategy?.behavior.case !== 'locked') {
    spec.runStrategy = ComputeInstanceRunStrategy.COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS;
  }

  const instanceTypeId = values.spec.instanceType.value.id.trim();
  const instanceTypeTenant = values.spec.instanceType.value.tenant?.trim();
  if (!values.spec.instanceType.locked && instanceTypeId) {
    spec.instanceType = {
      id: instanceTypeId,
      ...(instanceTypeTenant ? { tenant: instanceTypeTenant } : {}),
    };
  }

  const networkAttachment = values.spec.networking.networkAttachment;
  if (!networkAttachment.locked) {
    if (networkAttachment.value.useDefaultNetwork) {
      spec.networkAttachments = [];
    } else {
      const subnetId = networkAttachment.value.subnet.id.trim();
      if (subnetId) {
        spec.networkAttachments = [
          {
            subnet: { id: subnetId },
            securityGroups: networkAttachment.value.securityGroups
              .filter((sg) => sg.id.trim())
              .map((sg) => ({ id: sg.id })),
          },
        ];
      }
    }
  }

  if (!values.spec.networking.autoExternalIpAttachment.locked) {
    spec.autoExternalIpAttachment = values.spec.networking.autoExternalIpAttachment.value;
  }

  const sshKeyName = values.spec.sshKey.value.trim();
  if (!values.spec.sshKey.locked && sshKeyName) {
    spec.sshKey = { name: sshKeyName };
  }

  if (!values.spec.diskImage.locked) {
    const diskImageId = values.spec.diskImage.value.id.trim();
    const diskImageTenant = values.spec.diskImage.value.tenant?.trim();
    if (diskImageId) {
      spec.diskImage = {
        id: diskImageId,
        ...(diskImageTenant ? { tenant: diskImageTenant } : {}),
      };
    }
  }

  const userDataSource = getUserDataSourcePayload(values.spec.userData);
  if (userDataSource) {
    spec.userDataSource = userDataSource;
  } else if (!values.spec.userData.locked && values.spec.userData.skipCatalogDefault) {
    // Omission would reapply the previous OS family's catalog default.
    spec.userDataSource = {};
  }

  const bootDisk: { sizeGib?: number; storageTier?: { id?: string; name?: string } } = {};
  if (!values.spec.bootDisk.sizeGib.locked) {
    bootDisk.sizeGib = values.spec.bootDisk.sizeGib.value;
  }
  if (!values.spec.bootDisk.storageTier.locked) {
    Object.assign(bootDisk, tierField(values.spec.bootDisk.storageTier.value));
  }
  if (bootDisk.sizeGib !== undefined || bootDisk.storageTier) {
    spec.bootDisk = bootDisk;
  }

  if (!values.spec.additionalDisks.locked) {
    spec.additionalDisks = {
      items: values.spec.additionalDisks.value.map((disk) => ({
        sizeGib: disk.sizeGib,
        ...tierField(disk.storageTier),
      })),
    };
  }

  return {
    metadata: { name: values.metadata.name.trim(), project: values.metadata.project },
    spec,
  };
};

export const buildComputeInstancePriceEstimateRequest = (
  values: ComputeInstanceWizardValues,
  catalogItem?: ComputeInstanceCatalogItem,
) => {
  const instanceTypeId = values.spec.instanceType.value.id.trim();
  const additionalDisks = values.spec.additionalDisks.value;
  if (
    !values.catalogItemReference.id.trim() ||
    (!values.spec.instanceType.locked && !instanceTypeId) ||
    (!values.spec.additionalDisks.locked &&
      additionalDisks.some(
        (disk) =>
          !disk.sizeGib ||
          disk.sizeGib < 1 ||
          !Number.isInteger(disk.sizeGib) ||
          (!disk.storageTier.id.trim() && !disk.storageTier.name.trim()),
      ))
  ) {
    return undefined;
  }

  const { spec } = buildComputeInstanceCreatePayload(values, catalogItem);
  if (!spec?.catalogItem) {
    return undefined;
  }

  return {
    configuration: {
      project: values.metadata.project,
      service: {
        case: 'computeInstance' as const,
        value: {
          catalogItem: spec.catalogItem,
          ...(spec.instanceType ? { instanceType: spec.instanceType } : {}),
          ...(spec.additionalDisks ? { additionalDisks: spec.additionalDisks } : {}),
        },
      },
    },
  } satisfies MessageInitShape<typeof PriceEstimatesCreateRequestSchema>;
};
