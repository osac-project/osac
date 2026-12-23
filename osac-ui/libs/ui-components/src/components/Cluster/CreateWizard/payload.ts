import { type MessageInitShape } from '@bufbuild/protobuf';

import {
  ClusterNodeSetSchema,
  ClusterSchema,
  PriceEstimatesCreateRequestSchema,
} from '@osac/types';

import type { ClusterWizardValues } from './fields';

export const buildClusterCreatePayload = (
  values: ClusterWizardValues,
): MessageInitShape<typeof ClusterSchema> => {
  const spec: MessageInitShape<typeof ClusterSchema>['spec'] = {
    catalogItem: {
      id: values.catalogItemReference.id,
    },
  };

  if (!values.spec.pullSecretSecret.locked) {
    spec.pullSecretSecret = {
      name: values.spec.pullSecretSecret.value,
    };
  }

  const sshKey = values.spec.sshKey.value.trim();
  if (!values.spec.sshKey.locked && sshKey) {
    spec.sshKey = { name: sshKey };
  }

  if (!values.spec.versionName.locked && values.spec.versionName.value) {
    spec.version = { name: values.spec.versionName.value };
  }

  if (!values.spec.nodeSetRows.locked && !!values.spec.nodeSetRows.value.length) {
    const nodeSets: Record<string, MessageInitShape<typeof ClusterNodeSetSchema>> = {};
    for (const row of values.spec.nodeSetRows.value) {
      const nodeSet: MessageInitShape<typeof ClusterNodeSetSchema> = {
        size: row.size,
        worker: {
          case: 'bareMetal',
          value: { instanceType: { id: row.hostType.id } },
        },
      };
      nodeSets[row.name] = nodeSet;
    }
    spec.nodeSets = nodeSets;
  }

  const podCidr = values.spec.network.podCidr.locked
    ? ''
    : values.spec.network.podCidr.value.trim();
  const serviceCidr = values.spec.network.serviceCidr.locked
    ? ''
    : values.spec.network.serviceCidr.value.trim();
  if (podCidr || serviceCidr) {
    spec.network = {
      ...(podCidr ? { podCidr } : {}),
      ...(serviceCidr ? { serviceCidr } : {}),
    };
  }

  if (
    !values.spec.networkAttachment.locked &&
    !values.spec.networkAttachment.value.useDefaultNetwork
  ) {
    const subnetId = values.spec.networkAttachment.value.subnet.id.trim();
    if (subnetId) {
      const securityGroups = values.spec.networkAttachment.value.securityGroups
        .filter((group) => group.id.trim())
        .map((group) => ({ id: group.id }));
      spec.networkAttachment = {
        subnet: { id: subnetId },
        ...(securityGroups.length > 0 ? { securityGroups } : {}),
      };
    }
  }

  if (!values.spec.autoExternalIpAttachment.locked) {
    spec.autoExternalIpAttachment = values.spec.autoExternalIpAttachment.value;
  }

  return {
    metadata: { name: values.metadata.name.trim(), project: values.metadata.project },
    spec,
  };
};

export const buildClusterPriceEstimateRequest = (values: ClusterWizardValues) => {
  const rows = values.spec.nodeSetRows.value;
  if (
    !values.catalogItemReference.id.trim() ||
    (!values.spec.nodeSetRows.locked &&
      (!rows.length ||
        rows.some(
          (row) =>
            !row.name.trim() ||
            !row.hostType.id.trim() ||
            !row.size ||
            row.size < 1 ||
            !Number.isInteger(row.size),
        )))
  ) {
    return undefined;
  }

  const { spec } = buildClusterCreatePayload(values);
  if (!spec?.catalogItem) {
    return undefined;
  }

  return {
    configuration: {
      project: values.metadata.project,
      service: {
        case: 'cluster' as const,
        value: {
          catalogItem: spec.catalogItem,
          ...(spec.nodeSets ? { nodeSets: spec.nodeSets } : {}),
        },
      },
    },
  } satisfies MessageInitShape<typeof PriceEstimatesCreateRequestSchema>;
};
