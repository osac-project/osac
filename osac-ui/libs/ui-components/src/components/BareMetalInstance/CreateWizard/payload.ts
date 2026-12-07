import { MessageInitShape, create } from '@bufbuild/protobuf';

import {
  type BareMetalInstanceCatalogItem,
  BareMetalInstanceRunStrategy,
  BareMetalInstanceSchema,
  BareMetalNetworkAttachmentSchema,
} from '@osac/types';

import type { BareMetalInstanceWizardValues } from './fields';
import { catalogFieldPolicyLocked } from '../../catalog/catalogFieldPolicyDisplay';
import { getUserDataSourcePayload } from '../../ProvisioningWizard/fields/provisioningFieldValue';

export const buildBareMetalInstanceCreatePayload = (
  values: BareMetalInstanceWizardValues,
  catalogItem?: BareMetalInstanceCatalogItem,
): MessageInitShape<typeof BareMetalInstanceSchema> => {
  const sshKey = values.spec.sshKey.value.trim();
  const userDataSource = getUserDataSourcePayload(values.spec.userData);

  const bmi: MessageInitShape<typeof BareMetalInstanceSchema> = {
    metadata: { name: values.metadata.name.trim(), project: values.metadata.project },
    spec: {
      catalogItem: {
        id: values.catalogItemReference.id,
        ...(values.catalogItemReference.tenant
          ? { tenant: values.catalogItemReference.tenant }
          : {}),
      },
      ...(!catalogFieldPolicyLocked(catalogItem?.fields?.runStrategy) && {
        runStrategy: BareMetalInstanceRunStrategy.ALWAYS,
      }),
      ...(!values.spec.sshKey.locked &&
        sshKey && {
          sshKey: {
            name: sshKey,
            ...(values.spec.sshKeyTenant ? { tenant: values.spec.sshKeyTenant } : {}),
          },
        }),
      ...(userDataSource && { userDataSource }),
      ...(!values.spec.instanceType.locked &&
        values.spec.instanceType.value && {
          instanceType: {
            name: values.spec.instanceType.value,
            tenant: 'shared',
          },
        }),
      ...(!values.spec.diskImage.locked && {
        diskImage: {
          id: values.spec.diskImage.value.id,
          ...(values.spec.diskImage.value.tenant
            ? { tenant: values.spec.diskImage.value.tenant }
            : {}),
        },
      }),
    },
  };

  // Add networking configuration
  const networkAttachment = values.spec.networkAttachment;

  if (!networkAttachment.locked) {
    if (networkAttachment.value.useDefaultNetwork) {
      bmi.spec = {
        ...bmi.spec,
        networkAttachments: [],
      };
    } else {
      bmi.spec = {
        ...bmi.spec,
        networkAttachments: [
          create(BareMetalNetworkAttachmentSchema, {
            subnet: { id: networkAttachment.value.subnet.id },
            securityGroups: networkAttachment.value.securityGroups.map((sg) => ({ id: sg.id })),
          }),
        ],
      };
    }
  }

  if (!values.spec.autoExternalIpAttachment.locked) {
    bmi.spec = {
      ...bmi.spec,
      autoExternalIpAttachment: values.spec.autoExternalIpAttachment.value,
    };
  }

  return bmi;
};
