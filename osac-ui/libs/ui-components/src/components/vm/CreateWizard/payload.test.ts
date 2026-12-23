import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import {
  type ComputeInstanceCatalogItem,
  ComputeInstanceCatalogItemSchema,
  ComputeInstanceRunStrategy,
  ComputeInstanceSchema,
  MetadataSchema,
} from '@osac/types';

import { getComputeInstanceInitialValues } from './fields';
import {
  buildComputeInstanceCreatePayload,
  buildComputeInstancePriceEstimateRequest,
  createEmptyComputeInstanceValues,
} from './payload';
import { emptyResourceSelectValue } from '../../Form/resourceSelectValue';
import { provisioningFieldValue } from '../../ProvisioningWizard/fields/provisioningFieldValue';

const vmCatalogItem: ComputeInstanceCatalogItem = {
  $typeName: 'osac.public.v1.ComputeInstanceCatalogItem',
  id: 'catalog-rhel-9',
  metadata: {
    $typeName: 'osac.public.v1.Metadata',
    name: 'catalog-rhel-9',
    annotations: {},
    creator: 'foo',
    labels: {},
    project: 'foo',
    tenant: 'foo',
    version: 1,
  },
  title: 'RHEL 9 catalog',
  description: 'RHEL 9 base image',
  template: {
    $typeName: 'osac.public.v1.ComputeInstanceTemplateReference',
    id: 'tpl-rhel-9',
    name: 'tpl-rhel-9',
    project: '',
    tenant: 'foo',
  },
  published: true,
  templateParameters: {},
};

const buildValues = (project: string) => ({
  ...createEmptyComputeInstanceValues(),
  catalogItemReference: { name: vmCatalogItem.title, id: vmCatalogItem.id },
  metadata: { name: 'my-vm', project },
  spec: {
    ...createEmptyComputeInstanceValues().spec,
    instanceType: provisioningFieldValue({ id: 'standard-4-8', name: 'standard-4-8' }),
    networking: {
      networkAttachment: provisioningFieldValue({
        useDefaultNetwork: false,
        virtualNetwork: { id: 'vnet-1', name: 'vnet-1' },
        subnet: { id: 'subnet-1', name: 'subnet-1' },
        securityGroups: [{ id: 'sg-1', name: 'sg-1' }],
      }),
      autoExternalIpAttachment: provisioningFieldValue(false),
    },
  },
});

const baseValues = () => {
  const values = createEmptyComputeInstanceValues();
  return {
    ...values,
    catalogItemReference: { name: vmCatalogItem.title, id: vmCatalogItem.id },
    metadata: { name: 'web-01', project: '' },
    spec: {
      ...values.spec,
      instanceType: provisioningFieldValue({ id: 'standard-4-8', name: 'standard-4-8' }),
      networking: {
        networkAttachment: provisioningFieldValue({
          useDefaultNetwork: false,
          virtualNetwork: { id: 'vnet', name: 'vnet' },
          subnet: { id: 'subnet-1', name: 'subnet-1' },
          securityGroups: [{ id: 'sg-1', name: 'sg-1' }],
        }),
        autoExternalIpAttachment: provisioningFieldValue(false),
      },
    },
  };
};

describe('buildComputeInstanceCreatePayload', () => {
  it('builds a catalog-item create payload', () => {
    expect(buildComputeInstanceCreatePayload(buildValues(''), vmCatalogItem)).toEqual({
      metadata: { name: 'my-vm', project: '' },
      spec: {
        catalogItem: { id: vmCatalogItem.id, tenant: 'foo' },
        instanceType: { id: 'standard-4-8' },
        runStrategy: ComputeInstanceRunStrategy.COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS,
        networkAttachments: [
          {
            subnet: { id: 'subnet-1' },
            securityGroups: [{ id: 'sg-1' }],
          },
        ],
        autoExternalIpAttachment: false,
        additionalDisks: {
          items: [],
        },
      },
    });
  });

  it('carries the catalog item tenant so shared catalog items stay resolvable', () => {
    // A tenant-omitted reference resolves in the owner tenant and the server
    // rejects a global-public item with "reference must belong to the
    // selected tenant", so the payload must repeat the item's tenant.
    const sharedCatalogItem = create(ComputeInstanceCatalogItemSchema, {
      ...vmCatalogItem,
      metadata: create(MetadataSchema, {
        name: vmCatalogItem.metadata?.name,
        annotations: vmCatalogItem.metadata?.annotations,
        creator: vmCatalogItem.metadata?.creator,
        labels: vmCatalogItem.metadata?.labels,
        project: vmCatalogItem.metadata?.project,
        version: vmCatalogItem.metadata?.version,
        tenant: 'shared',
      }),
    });

    const payload = buildComputeInstanceCreatePayload(buildValues(''), sharedCatalogItem);

    expect(payload.spec?.catalogItem).toEqual({ id: vmCatalogItem.id, tenant: 'shared' });
  });

  it('carries the tenant of user-selected shared instance types and disk images', () => {
    const values = buildValues('');
    values.spec.instanceType = provisioningFieldValue({
      id: 'standard-4-8',
      name: 'standard-4-8',
      tenant: 'shared',
    });
    values.spec.diskImage = provisioningFieldValue({
      id: 'rhel-9',
      name: 'rhel-9',
      tenant: 'shared',
    });
    values.spec.bootDisk.storageTier = provisioningFieldValue({
      id: 'tier-1',
      name: 'tier-1',
      tenant: 'shared',
    });

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.instanceType).toEqual({ id: 'standard-4-8', tenant: 'shared' });
    expect(payload.spec?.diskImage).toEqual({ id: 'rhel-9', tenant: 'shared' });
    // Storage tier references are legacy {id, name} shapes with no tenant
    // field; the server resolves them across tenants.
    expect(payload.spec?.bootDisk?.storageTier).toEqual({ id: 'tier-1', name: 'tier-1' });
  });

  it.each([
    ['default (no project)', ''],
    ['top-level project', 'my-project'],
    ['nested project path', 'parent.child'],
  ])('passes the selected %s through to metadata.project', (_label, project) => {
    expect(buildComputeInstanceCreatePayload(buildValues(project), vmCatalogItem).metadata).toEqual(
      {
        name: 'my-vm',
        project,
      },
    );
  });

  it('sends inline user data when the inline source is selected', () => {
    const values = baseValues();
    values.spec.userData = provisioningFieldValue({
      source: 'inline',
      inline: '  #cloud-config\nusers: []  ',
      secret: 'stale-secret',
    });

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.userDataSource).toEqual({
      source: { case: 'inline', value: '#cloud-config\nusers: []' },
    });
    expect(create(ComputeInstanceSchema, payload).spec?.userDataSource?.source).toEqual({
      case: 'inline',
      value: '#cloud-config\nusers: []',
    });
    expect(payload.spec).not.toHaveProperty('userData');
    expect(payload.spec).not.toHaveProperty('userDataSecret');
  });

  it('sends a Secret reference when the Secret source is selected', () => {
    const values = baseValues();
    values.spec.userData = provisioningFieldValue({
      source: 'secret',
      inline: 'stale inline data',
      secret: '  cloud-init  ',
    });

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.userDataSource).toEqual({
      source: { case: 'secret', value: { name: 'cloud-init' } },
    });
    expect(create(ComputeInstanceSchema, payload).spec?.userDataSource?.source).toMatchObject({
      case: 'secret',
      value: { name: 'cloud-init' },
    });
    expect(payload.spec).not.toHaveProperty('userData');
    expect(payload.spec).not.toHaveProperty('userDataSecret');
  });

  it('omits user data when the selected source is empty', () => {
    const values = baseValues();
    values.spec.userData = provisioningFieldValue({
      source: 'secret',
      inline: 'stale inline data',
      secret: '   ',
    });

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec).not.toHaveProperty('userData');
    expect(payload.spec).not.toHaveProperty('userDataSecret');
    expect(payload.spec).not.toHaveProperty('userDataSource');
  });

  it('omits an empty inline source when an editable default is cleared', () => {
    const values = baseValues();
    values.spec.userData = provisioningFieldValue({ source: 'inline', inline: '', secret: '' });
    const catalogItem = create(ComputeInstanceCatalogItemSchema, {
      id: vmCatalogItem.id,
      fields: {
        userDataSource: {
          behavior: {
            case: 'editable',
            value: { defaultValue: { source: { case: 'inline', value: 'cloud-init' } } },
          },
        },
      },
    });

    const payload = buildComputeInstanceCreatePayload(values, catalogItem);

    expect(payload.spec).not.toHaveProperty('userDataSource');
  });

  it('omits a locked user data source so the catalog policy can apply it', () => {
    const values = baseValues();
    values.spec.userData = provisioningFieldValue(
      { source: 'secret', inline: 'stale inline data', secret: 'cloud-init' },
      true,
    );

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec).not.toHaveProperty('userDataSource');
  });
});

describe('buildComputeInstancePriceEstimateRequest', () => {
  it('reuses the create payload mapping for explicit estimate values', () => {
    const values = baseValues();
    values.metadata.project = 'team-a';
    values.spec.additionalDisks = provisioningFieldValue([
      { sizeGib: 80, storageTier: { id: 'tier-fast', name: 'fast' } },
    ]);

    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toEqual({
      configuration: {
        project: 'team-a',
        service: {
          case: 'computeInstance',
          value: {
            catalogItem: { id: vmCatalogItem.id, tenant: 'foo' },
            instanceType: { id: 'standard-4-8' },
            additionalDisks: {
              items: [{ sizeGib: 80, storageTier: { id: 'tier-fast', name: 'fast' } }],
            },
          },
        },
      },
    });
  });

  it('does not build a request until the catalog item and instance type are selected', () => {
    const values = baseValues();
    values.spec.instanceType.value = emptyResourceSelectValue();
    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toBeUndefined();

    values.spec.instanceType.value = { id: 'standard-4-8', name: 'standard-4-8' };
    values.catalogItemReference.id = '';
    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toBeUndefined();
  });

  it('omits the boot disk and disk image from the estimate configuration', () => {
    const values = baseValues();
    values.spec.bootDisk.sizeGib = provisioningFieldValue(100);
    values.spec.bootDisk.storageTier = provisioningFieldValue({ id: 'tier-fast', name: 'fast' });
    values.spec.diskImage = provisioningFieldValue({ id: 'fedora-9', name: 'fedora-9' });

    const service = buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)?.configuration
      ?.service?.value;
    expect(service).toBeDefined();
    expect(service).not.toHaveProperty('bootDisk');
    expect(service).not.toHaveProperty('diskImage');
  });

  it('carries the selected tenants into the estimate references', () => {
    const values = baseValues();
    values.spec.instanceType = provisioningFieldValue({
      id: 'standard-4-8',
      name: 'standard-4-8',
      tenant: 'shared',
    });

    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toEqual({
      configuration: {
        project: '',
        service: {
          case: 'computeInstance',
          value: {
            catalogItem: { id: vmCatalogItem.id, tenant: 'foo' },
            instanceType: { id: 'standard-4-8', tenant: 'shared' },
            additionalDisks: { items: [] },
          },
        },
      },
    });
  });

  it('omits locked instance and disk defaults from the estimate configuration', () => {
    const values = baseValues();
    values.spec.instanceType.locked = true;
    values.spec.additionalDisks = provisioningFieldValue(
      [{ sizeGib: undefined, storageTier: emptyResourceSelectValue() }],
      true,
    );

    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toEqual({
      configuration: {
        project: '',
        service: {
          case: 'computeInstance',
          value: { catalogItem: { id: vmCatalogItem.id, tenant: 'foo' } },
        },
      },
    });
  });

  it('builds an estimate when a locked instance type has no ID', () => {
    const values = baseValues();
    values.spec.instanceType = provisioningFieldValue(emptyResourceSelectValue(), true);
    values.spec.additionalDisks.locked = true;

    expect(buildComputeInstancePriceEstimateRequest(values, vmCatalogItem)).toEqual({
      configuration: {
        project: '',
        service: {
          case: 'computeInstance',
          value: { catalogItem: { id: vmCatalogItem.id, tenant: 'foo' } },
        },
      },
    });
  });
});

describe('getComputeInstanceInitialValues — user data source', () => {
  it('defaults to an editable empty inline source when the policy is absent', () => {
    const values = getComputeInstanceInitialValues(vmCatalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'inline', inline: '', secret: '' },
      locked: false,
    });
  });

  it('loads an editable inline default while allowing replacement', () => {
    const catalogItem = create(ComputeInstanceCatalogItemSchema, {
      id: 'catalog-rhel-9',
      fields: {
        userDataSource: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
                source: { case: 'inline', value: '#cloud-config\nusers: []' },
              },
            },
          },
        },
      },
    });

    const values = getComputeInstanceInitialValues(catalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'inline', inline: '#cloud-config\nusers: []', secret: '' },
      locked: false,
    });
  });

  it('loads an editable Secret default while allowing replacement', () => {
    const catalogItem = create(ComputeInstanceCatalogItemSchema, {
      id: 'catalog-rhel-9',
      fields: {
        userDataSource: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
                source: { case: 'secret', value: { name: 'catalog-user-data' } },
              },
            },
          },
        },
      },
    });

    const values = getComputeInstanceInitialValues(catalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'secret', inline: '', secret: 'catalog-user-data' },
      locked: false,
    });
  });

  it.each([
    [
      'inline',
      { source: { case: 'inline', value: '#cloud-config' } },
      { value: { source: 'inline', inline: '#cloud-config', secret: '' }, locked: true },
    ],
    [
      'Secret',
      { source: { case: 'secret', value: { name: 'catalog-user-data' } } },
      {
        value: { source: 'secret', inline: '', secret: 'catalog-user-data' },
        locked: true,
      },
    ],
  ] as const)(
    'loads a locked %s source and prevents overrides',
    (_label, source, expectedSource) => {
      const catalogItem = create(ComputeInstanceCatalogItemSchema, {
        id: 'catalog-rhel-9',
        fields: {
          userDataSource: {
            behavior: { case: 'locked', value: source },
          },
        },
      });

      const values = getComputeInstanceInitialValues(catalogItem);

      expect(values.spec.userData).toEqual(expectedSource);
    },
  );
});

describe('buildComputeInstanceCreatePayload — disk storage tiers', () => {
  it('sends the boot disk tier id and name', () => {
    const values = baseValues();
    values.spec.bootDisk = {
      sizeGib: provisioningFieldValue(20),
      storageTier: provisioningFieldValue({ id: 'id-balanced', name: 'balanced' }),
    };

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.bootDisk).toEqual({
      sizeGib: 20,
      storageTier: { id: 'id-balanced', name: 'balanced' },
    });
  });

  it('omits storage_tier from the boot disk when no tier is selected', () => {
    const values = baseValues();
    values.spec.bootDisk = {
      sizeGib: provisioningFieldValue(20),
      storageTier: provisioningFieldValue(emptyResourceSelectValue()),
    };

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.bootDisk).toEqual({ sizeGib: 20 });
    expect(payload.spec?.bootDisk).not.toHaveProperty('storageTier');
  });

  it('carries both the boot disk tier and each additional disk tier', () => {
    const values = baseValues();
    values.spec.bootDisk = {
      sizeGib: provisioningFieldValue(20),
      storageTier: provisioningFieldValue({ id: 'id-fast', name: 'fast' }),
    };
    values.spec.additionalDisks = provisioningFieldValue([
      { sizeGib: 100, storageTier: { id: 'id-bulk', name: 'bulk' } },
    ]);

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.bootDisk).toEqual({
      sizeGib: 20,
      storageTier: { id: 'id-fast', name: 'fast' },
    });
    expect(payload.spec?.additionalDisks?.items).toEqual([
      { sizeGib: 100, storageTier: { id: 'id-bulk', name: 'bulk' } },
    ]);
  });

  it('sends an empty additional_disks list when no rows are present', () => {
    const values = baseValues();
    values.spec.additionalDisks = provisioningFieldValue([]);

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.additionalDisks?.items).toEqual([]);
  });

  it('sends an empty additional_disks list when all editable catalog disks are removed', () => {
    const catalogItem = create(ComputeInstanceCatalogItemSchema, {
      id: vmCatalogItem.id,
      fields: {
        additionalDisks: {
          behavior: {
            case: 'editable',
            value: { defaultValue: { items: [{ sizeGib: 100 }] } },
          },
        },
      },
    });
    const values = getComputeInstanceInitialValues(catalogItem);
    values.metadata.name = 'my-vm';
    values.spec.additionalDisks.value = [];

    const payload = buildComputeInstanceCreatePayload(values, catalogItem);

    expect(payload.spec?.additionalDisks?.items).toEqual([]);
  });
});

describe('buildComputeInstanceCreatePayload — useDefaultNetwork', () => {
  it('sends an empty networkAttachments list when useDefaultNetwork is true', () => {
    const values = baseValues();
    values.spec.networking.networkAttachment.value.useDefaultNetwork = true;

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.networkAttachments).toEqual([]);
  });

  it('includes networkAttachments when useDefaultNetwork is false and subnet is set', () => {
    const values = baseValues();
    values.spec.networking.networkAttachment.value.useDefaultNetwork = false;

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.networkAttachments).toHaveLength(1);
    expect(payload.spec?.networkAttachments).toEqual([
      {
        subnet: { id: 'subnet-1' },
        securityGroups: [{ id: 'sg-1' }],
      },
    ]);
    expect(payload.spec?.networkAttachments?.[0]).not.toHaveProperty('primary');
  });

  it('omits networkAttachments when useDefaultNetwork is false but subnet is empty', () => {
    const values = baseValues();
    values.spec.networking.networkAttachment.value.useDefaultNetwork = false;
    values.spec.networking.networkAttachment.value.subnet = emptyResourceSelectValue();

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec).not.toHaveProperty('networkAttachments');
  });

  it('filters out security groups with empty IDs', () => {
    const values = baseValues();
    values.spec.networking.networkAttachment.value.useDefaultNetwork = false;
    values.spec.networking.networkAttachment.value.securityGroups = [
      { id: 'sg-1', name: 'sg-1' },
      { id: '', name: '' },
      { id: 'sg-2', name: 'sg-2' },
    ];

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.networkAttachments).toEqual([
      {
        subnet: { id: 'subnet-1' },
        securityGroups: [{ id: 'sg-1' }, { id: 'sg-2' }],
      },
    ]);
  });
});

describe('getComputeInstanceInitialValues — instance type', () => {
  it('preselects the catalog instance type id when the policy provides one', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        instanceType: {
          behavior: {
            case: 'editable',
            value: { defaultValue: { id: 'it-small', name: 'u1-small', tenant: 'shared' } },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.instanceType).toEqual({
      value: { id: 'it-small', name: 'u1-small', tenant: 'shared' },
      locked: false,
    });
  });

  it('locks the instance type when the catalog policy is locked', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        instanceType: {
          behavior: {
            case: 'locked',
            value: { id: 'it-small', name: 'u1-small', tenant: 'shared' },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.instanceType).toEqual({
      value: { id: 'it-small', name: 'u1-small', tenant: 'shared' },
      locked: true,
    });
  });
});

describe('getComputeInstanceInitialValues — disk image', () => {
  it('loads a locked catalog disk image into the wizard', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        diskImage: {
          behavior: {
            case: 'locked',
            value: { id: 'disk-image-rhel', name: 'rhel' },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.diskImage).toEqual({
      value: { id: 'disk-image-rhel', name: 'rhel' },
      locked: true,
    });
  });

  it('loads an editable catalog disk image default into the wizard', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        diskImage: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: { id: 'disk-image-fedora', name: 'fedora' },
            },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.diskImage).toEqual({
      value: { id: 'disk-image-fedora', name: 'fedora' },
      locked: false,
    });
  });
});

describe('getComputeInstanceInitialValues — user data', () => {
  it('loads an editable catalog user-data default into the wizard', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        userDataSource: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
                source: { case: 'inline', value: '#cloud-config\nruncmd: []' },
              },
            },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'inline', inline: '#cloud-config\nruncmd: []', secret: '' },
      locked: false,
    });
  });
});

describe('getComputeInstanceInitialValues — network attachments', () => {
  it('locks the attachment unit without locking nested pickers', () => {
    const values = getComputeInstanceInitialValues({
      ...vmCatalogItem,
      fields: {
        networkAttachments: {
          behavior: {
            case: 'locked',
            value: {
              items: [
                {
                  subnet: { id: 'subnet-1', name: 'subnet-a' },
                  securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
                },
              ],
            },
          },
        },
      },
    } as ComputeInstanceCatalogItem);

    expect(values.spec.networking.networkAttachment).toEqual({
      value: {
        useDefaultNetwork: false,
        virtualNetwork: emptyResourceSelectValue(),
        subnet: { id: 'subnet-1', name: 'subnet-a' },
        securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
      },
      locked: true,
    });
  });
});

describe('buildComputeInstanceCreatePayload — locked catalog fields', () => {
  it('omits a locked instance type so the catalog policy can apply it', () => {
    const values = baseValues();
    values.spec.instanceType = provisioningFieldValue(
      { id: 'standard-4-8', name: 'standard-4-8' },
      true,
    );

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec).not.toHaveProperty('instanceType');
  });

  it('sends instance type when the catalog policy is not locked', () => {
    const values = baseValues();
    values.spec.instanceType = provisioningFieldValue({ id: 'standard-4-8', name: 'standard-4-8' });

    expect(buildComputeInstanceCreatePayload(values, vmCatalogItem).spec?.instanceType).toEqual({
      id: 'standard-4-8',
    });
  });

  it('omits run_strategy when the catalog policy locks it', () => {
    const values = baseValues();
    const lockedCatalogItem: ComputeInstanceCatalogItem = {
      ...vmCatalogItem,
      fields: {
        runStrategy: {
          behavior: {
            case: 'locked',
            value: ComputeInstanceRunStrategy.COMPUTE_INSTANCE_RUN_STRATEGY_HALTED,
          },
        },
      },
    } as ComputeInstanceCatalogItem;

    const payload = buildComputeInstanceCreatePayload(values, lockedCatalogItem);

    expect(payload.spec).not.toHaveProperty('runStrategy');
  });

  it('sends run_strategy ALWAYS when the catalog policy does not lock it', () => {
    const values = baseValues();

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.runStrategy).toBe(
      ComputeInstanceRunStrategy.COMPUTE_INSTANCE_RUN_STRATEGY_ALWAYS,
    );
  });

  it('includes the selected disk image reference', () => {
    const values = baseValues();
    values.spec.diskImage.value = { id: 'disk-image-1', name: 'rhel' };

    expect(buildComputeInstanceCreatePayload(values, vmCatalogItem).spec?.diskImage).toEqual({
      id: 'disk-image-1',
    });
  });

  it('omits a locked disk image so the catalog policy can apply it', () => {
    const values = baseValues();
    values.spec.diskImage = provisioningFieldValue({ id: 'disk-image-1', name: 'rhel' }, true);

    expect(buildComputeInstanceCreatePayload(values, vmCatalogItem).spec).not.toHaveProperty(
      'diskImage',
    );
  });

  it('omits locked SSH key, user data, disks, networking, and auto external IP', () => {
    const values = baseValues();
    values.spec.sshKey = provisioningFieldValue('my-ssh-key', true);
    values.spec.diskImage = provisioningFieldValue({ id: 'disk-image-1', name: 'rhel' }, true);
    values.spec.userData = provisioningFieldValue(
      { source: 'inline', inline: '#cloud-config', secret: '' },
      true,
    );
    values.spec.bootDisk = {
      sizeGib: provisioningFieldValue(20, true),
      storageTier: provisioningFieldValue({ id: 'id-balanced', name: 'balanced' }, true),
    };
    values.spec.additionalDisks = provisioningFieldValue(
      [{ sizeGib: 100, storageTier: { id: 'id-bulk', name: 'bulk' } }],
      true,
    );
    values.spec.networking.networkAttachment = provisioningFieldValue(
      values.spec.networking.networkAttachment.value,
      true,
    );
    values.spec.networking.autoExternalIpAttachment = provisioningFieldValue(true, true);

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec).not.toHaveProperty('sshKey');
    expect(payload.spec).not.toHaveProperty('diskImage');
    expect(payload.spec).not.toHaveProperty('userData');
    expect(payload.spec).not.toHaveProperty('bootDisk');
    expect(payload.spec).not.toHaveProperty('additionalDisks');
    expect(payload.spec).not.toHaveProperty('networkAttachments');
    expect(payload.spec).not.toHaveProperty('autoExternalIpAttachment');
  });
});

describe('buildComputeInstanceCreatePayload — autoExternalIpAttachment', () => {
  it('includes autoExternalIpAttachment when disabled so catalog defaults are not applied', () => {
    const values = baseValues();
    values.spec.networking.autoExternalIpAttachment.value = false;

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.autoExternalIpAttachment).toBe(false);
  });

  it('sets autoExternalIpAttachment when enabled', () => {
    const values = baseValues();
    values.spec.networking.autoExternalIpAttachment.value = true;

    const payload = buildComputeInstanceCreatePayload(values, vmCatalogItem);

    expect(payload.spec?.autoExternalIpAttachment).toBe(true);
  });
});
