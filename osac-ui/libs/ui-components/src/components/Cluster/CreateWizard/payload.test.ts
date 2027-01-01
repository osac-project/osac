import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { ClusterCatalogItemSchema } from '@osac/types';

import { createEmptyClusterValues, createEmptyNodeSetRow } from './fields';
import { buildClusterCreatePayload, buildClusterPriceEstimateRequest } from './payload';
import { provisioningFieldValue } from '../../ProvisioningWizard/fields/provisioningFieldValue';

const clusterCatalogItemInit: MessageInitShape<typeof ClusterCatalogItemSchema> = {
  id: 'catalog-openshift-4',
  metadata: {
    name: 'catalog-openshift-4',
    creator: 'foo',
    project: 'foo',
    tenant: 'foo',
    version: 1,
  },
  title: 'OpenShift 4 cluster',
  description: 'Standard OpenShift cluster offering',
  template: {
    id: 'tpl-openshift-4',
  },
  published: true,
};

const clusterCatalogItem = create(ClusterCatalogItemSchema, clusterCatalogItemInit);

describe('buildClusterCreatePayload', () => {
  it('builds catalog-item create payload with node sets keyed by user-defined IDs', () => {
    const row = createEmptyNodeSetRow();
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        sshKey: provisioningFieldValue('tenant-ssh-key'),
        pullSecretSecret: provisioningFieldValue('pull-secret'),
        versionName: provisioningFieldValue('4-17-0'),
        nodeSetRows: provisioningFieldValue([
          {
            ...row,
            name: 'production',
            hostType: { id: 'acme_1tb', name: 'acme_1tb' },
            size: 3,
          },
        ]),
        network: {
          podCidr: provisioningFieldValue('10.128.0.0/14'),
          serviceCidr: provisioningFieldValue(''),
        },
      },
    };

    expect(buildClusterCreatePayload(values)).toEqual({
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        catalogItem: { id: clusterCatalogItem.id },
        sshKey: { name: 'tenant-ssh-key' },
        pullSecretSecret: { name: 'pull-secret' },
        version: { name: '4-17-0' },
        nodeSets: {
          production: {
            size: 3,
            worker: {
              case: 'bareMetal',
              value: { instanceType: { id: 'acme_1tb' } },
            },
          },
        },
        network: {
          podCidr: '10.128.0.0/14',
        },
        autoExternalIpAttachment: false,
      },
    });
  });

  it('carries the catalog item and worker type tenants into the create references', () => {
    const row = createEmptyNodeSetRow();
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: {
        name: clusterCatalogItem.title,
        id: clusterCatalogItem.id,
        tenant: 'foo',
      },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        nodeSetRows: provisioningFieldValue([
          {
            ...row,
            name: 'production',
            hostType: { id: 'acme_1tb', name: 'acme_1tb', tenant: 'shared' },
            size: 3,
          },
        ]),
      },
    };

    expect(buildClusterCreatePayload(values).spec).toMatchObject({
      catalogItem: { id: clusterCatalogItem.id, tenant: 'foo' },
      nodeSets: {
        production: {
          size: 3,
          worker: {
            case: 'bareMetal',
            value: { instanceType: { id: 'acme_1tb', tenant: 'shared' } },
          },
        },
      },
    });
  });

  it('omits blank optional fields, version, and node sets when no rows exist', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'empty-pools', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        versionName: provisioningFieldValue(''),
        nodeSetRows: provisioningFieldValue([]),
        network: { podCidr: provisioningFieldValue(''), serviceCidr: provisioningFieldValue('') },
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).toEqual({
      catalogItem: { id: clusterCatalogItem.id },
      pullSecretSecret: { name: 'secret' },
      autoExternalIpAttachment: false,
    });
    expect(payload.spec).not.toHaveProperty('version');
    expect(payload.spec).not.toHaveProperty('nodeSets');
    expect(payload.spec).not.toHaveProperty('network');
  });

  it('omits networkAttachment when useDefaultNetwork is true', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        networkAttachment: provisioningFieldValue({
          useDefaultNetwork: true,
          virtualNetwork: { id: 'vn-1', name: 'vn-1' },
          subnet: { id: 'subnet-1', name: 'subnet-1' },
          securityGroups: [{ id: 'sg-1', name: 'sg-1' }],
        }),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).not.toHaveProperty('networkAttachment');
  });

  it('omits networkAttachment when useDefaultNetwork is false but pickers are empty', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        networkAttachment: provisioningFieldValue({
          useDefaultNetwork: false,
          virtualNetwork: { id: '', name: '' },
          subnet: { id: '', name: '' },
          securityGroups: [],
        }),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).not.toHaveProperty('networkAttachment');
  });

  it('includes selected security groups with a custom subnet', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        networkAttachment: provisioningFieldValue({
          useDefaultNetwork: false,
          virtualNetwork: { id: 'vn-1', name: 'tenant-vn' },
          subnet: { id: 'my-subnet', name: 'tenant-subnet' },
          securityGroups: [
            { id: 'sg-1', name: 'default-sg-1' },
            { id: 'sg-2', name: 'default-sg-2' },
          ],
        }),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec?.networkAttachment).toEqual({
      subnet: { id: 'my-subnet' },
      securityGroups: [{ id: 'sg-1' }, { id: 'sg-2' }],
    });
    expect(payload.spec).not.toHaveProperty('networkAttachments');
    expect(payload.spec?.networkAttachment).not.toHaveProperty('interface');
    expect(payload.spec?.networkAttachment).not.toHaveProperty('primary');
  });

  it('leaves security group selection to the server when none is chosen', () => {
    const values = createEmptyClusterValues();
    values.spec.networkAttachment.value = {
      useDefaultNetwork: false,
      virtualNetwork: { id: 'vn-1', name: 'tenant-vn' },
      subnet: { id: 'subnet-1', name: 'tenant-subnet' },
      securityGroups: [],
    };

    expect(buildClusterCreatePayload(values).spec?.networkAttachment).toEqual({
      subnet: { id: 'subnet-1' },
    });
  });

  it('includes autoExternalIpAttachment when true', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        autoExternalIpAttachment: provisioningFieldValue(true),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec?.autoExternalIpAttachment).toBe(true);
  });

  it('includes autoExternalIpAttachment when false so catalog defaults are not applied', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        autoExternalIpAttachment: provisioningFieldValue(false),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec?.autoExternalIpAttachment).toBe(false);
  });

  it.each([
    ['default (no project)', ''],
    ['top-level project', 'my-project'],
    ['nested project path', 'parent.child'],
  ])('passes the selected %s through to metadata.project', (_label, project) => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'my-cluster', project },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
      },
    };

    expect(buildClusterCreatePayload(values).metadata).toEqual({
      name: 'my-cluster',
      project,
    });
  });
});

describe('buildClusterCreatePayload — locked catalog fields', () => {
  it('omits a locked operator override and sends an editable replacement list', () => {
    const values = createEmptyClusterValues();
    values.spec.addOnOperators = provisioningFieldValue(
      [{ id: 'gpu', name: 'gpu', tenant: 'shared', project: 'platform' }],
      true,
    );
    expect(buildClusterCreatePayload(values).spec).not.toHaveProperty('addOnOperators');

    values.spec.addOnOperators.locked = false;
    expect(buildClusterCreatePayload(values).spec?.addOnOperators).toEqual({
      items: [{ id: 'gpu', name: 'gpu', tenant: 'shared', project: 'platform' }],
    });
  });

  it('omits a locked version so the catalog policy can apply it', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'locked-version', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        versionName: provisioningFieldValue('4-22-0', true),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).not.toHaveProperty('version');
    expect(payload.spec?.pullSecretSecret).toEqual({ name: 'secret' });
  });

  it('sends version when the catalog policy is not locked', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'editable-version', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        versionName: provisioningFieldValue('4-20-0'),
      },
    };

    expect(buildClusterCreatePayload(values).spec?.version).toEqual({
      name: '4-20-0',
    });
  });

  it('omits locked node sets, CIDRs, SSH key, and auto external IP', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'locked-fields', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('secret'),
        sshKey: provisioningFieldValue('tenant-ssh-key', true),
        nodeSetRows: provisioningFieldValue(
          [
            {
              ...createEmptyNodeSetRow(),
              name: 'workers',
              hostType: { id: 'bmit-worker', name: 'worker' },
              size: 2,
            },
          ],
          true,
        ),
        network: {
          podCidr: provisioningFieldValue('10.128.0.0/14', true),
          serviceCidr: provisioningFieldValue('172.30.0.0/16', true),
        },
        autoExternalIpAttachment: provisioningFieldValue(true, true),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).not.toHaveProperty('sshKey');
    expect(payload.spec).not.toHaveProperty('nodeSets');
    expect(payload.spec).not.toHaveProperty('network');
    expect(payload.spec).not.toHaveProperty('autoExternalIpAttachment');
  });

  it('omits a locked pull secret and custom network attachment', () => {
    const values = {
      ...createEmptyClusterValues(),
      catalogItemReference: { name: clusterCatalogItem.title, id: clusterCatalogItem.id },
      metadata: { name: 'locked-attachment', project: '' },
      spec: {
        ...createEmptyClusterValues().spec,
        pullSecretSecret: provisioningFieldValue('catalog-secret', true),
        networkAttachment: provisioningFieldValue(
          {
            useDefaultNetwork: false,
            virtualNetwork: { id: 'vn-1', name: 'vn-1' },
            subnet: { id: 'subnet-1', name: 'subnet-1' },
            securityGroups: [{ id: 'sg-1', name: 'sg-1' }],
          },
          true,
        ),
      },
    };

    const payload = buildClusterCreatePayload(values);
    expect(payload.spec).not.toHaveProperty('pullSecretSecret');
    expect(payload.spec).not.toHaveProperty('networkAttachment');
  });
});

describe('buildClusterPriceEstimateRequest', () => {
  it('reuses the create payload mapping for explicit node sets and project', () => {
    const values = createEmptyClusterValues();
    values.catalogItemReference = { name: 'OpenShift 4', id: clusterCatalogItem.id };
    values.metadata.project = 'team-a';
    values.spec.nodeSetRows.value = [
      {
        ...createEmptyNodeSetRow(),
        name: 'workers',
        hostType: { id: 'worker-type', name: 'worker' },
        size: 3,
      },
    ];

    expect(buildClusterPriceEstimateRequest(values)).toEqual({
      configuration: {
        project: 'team-a',
        service: {
          case: 'cluster',
          value: {
            catalogItem: { id: clusterCatalogItem.id },
            nodeSets: {
              workers: {
                size: 3,
                worker: { case: 'bareMetal', value: { instanceType: { id: 'worker-type' } } },
              },
            },
          },
        },
      },
    });
  });

  it('carries the catalog item and worker type tenants into the estimate references', () => {
    const values = createEmptyClusterValues();
    values.catalogItemReference = { name: 'OpenShift 4', id: clusterCatalogItem.id, tenant: 'foo' };
    values.spec.nodeSetRows.value = [
      {
        ...createEmptyNodeSetRow(),
        name: 'workers',
        hostType: { id: 'worker-type', name: 'worker', tenant: 'shared' },
        size: 3,
      },
    ];

    expect(buildClusterPriceEstimateRequest(values)).toEqual({
      configuration: {
        project: '',
        service: {
          case: 'cluster',
          value: {
            catalogItem: { id: clusterCatalogItem.id, tenant: 'foo' },
            nodeSets: {
              workers: {
                size: 3,
                worker: {
                  case: 'bareMetal',
                  value: { instanceType: { id: 'worker-type', tenant: 'shared' } },
                },
              },
            },
          },
        },
      },
    });
  });

  it('does not build a request when catalog or editable node sets are incomplete', () => {
    const values = createEmptyClusterValues();
    values.spec.nodeSetRows.value = [
      {
        ...createEmptyNodeSetRow(),
        name: 'workers',
        hostType: { id: 'worker-type', name: 'worker' },
        size: 1,
      },
    ];
    expect(buildClusterPriceEstimateRequest(values)).toBeUndefined();

    values.catalogItemReference = { name: 'OpenShift 4', id: clusterCatalogItem.id };
    values.spec.nodeSetRows.value = [];
    expect(buildClusterPriceEstimateRequest(values)).toBeUndefined();
  });
});
