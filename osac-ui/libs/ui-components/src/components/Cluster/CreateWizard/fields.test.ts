import { type MessageInitShape, create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { ClusterCatalogItemSchema } from '@osac/types';

import { getInitialFormValues } from './fields';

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

describe('getInitialFormValues — node sets', () => {
  it('prepopulates and locks node set rows from a locked catalog policy', () => {
    const values = getInitialFormValues(
      create(ClusterCatalogItemSchema, {
        ...clusterCatalogItemInit,
        fields: {
          nodeSets: {
            behavior: {
              case: 'locked',
              value: {
                items: {
                  workers: {
                    size: 2,
                    worker: {
                      case: 'bareMetal',
                      value: {
                        instanceType: { id: 'bmit-worker', name: 'worker', tenant: 'shared' },
                      },
                    },
                  },
                },
              },
            },
          },
        },
      }),
    );

    expect(values.spec.nodeSetRows.locked).toBe(true);
    expect(values.spec.nodeSetRows.value).toHaveLength(1);
    expect(values.spec.nodeSetRows.value[0]).toMatchObject({
      name: 'workers',
      hostType: { id: 'bmit-worker', name: 'worker' },
      size: 2,
    });
  });

  it('prepopulates editable node set host types from catalog defaults', () => {
    const values = getInitialFormValues(
      create(ClusterCatalogItemSchema, {
        ...clusterCatalogItemInit,
        fields: {
          nodeSets: {
            behavior: {
              case: 'editable',
              value: {
                defaultValue: {
                  items: {
                    workers: {
                      size: 3,
                      worker: {
                        case: 'bareMetal',
                        value: {
                          instanceType: { id: 'bmit-gpu', name: 'gpu-host' },
                        },
                      },
                    },
                    infra: {
                      size: 1,
                      worker: {
                        case: 'bareMetal',
                        value: {
                          instanceType: { id: 'bmit-worker', name: 'worker' },
                        },
                      },
                    },
                  },
                },
              },
            },
          },
        },
      }),
    );

    expect(values.spec.nodeSetRows.locked).toBe(false);
    const workerRow = values.spec.nodeSetRows.value.find((row) => row.name === 'workers');
    expect(workerRow?.hostType).toMatchObject({ id: 'bmit-gpu', name: 'gpu-host' });
    expect(workerRow?.size).toBe(3);
    const infraRow = values.spec.nodeSetRows.value.find((row) => row.name === 'infra');
    expect(infraRow?.hostType).toMatchObject({ id: 'bmit-worker', name: 'worker' });
    expect(infraRow?.size).toBe(1);
  });

  it('keeps an empty unlocked row when the catalog does not govern node sets', () => {
    const values = getInitialFormValues(clusterCatalogItem);

    expect(values.spec.nodeSetRows.locked).toBe(false);
    expect(values.spec.nodeSetRows.value).toHaveLength(1);
    expect(values.spec.nodeSetRows.value[0]).toMatchObject({
      name: '',
      hostType: { id: '', name: '' },
      size: undefined,
    });
  });
});

describe('getInitialFormValues — network attachment', () => {
  it('locks the attachment unit without locking nested pickers', () => {
    const values = getInitialFormValues(
      create(ClusterCatalogItemSchema, {
        ...clusterCatalogItemInit,
        fields: {
          networkAttachment: {
            behavior: {
              case: 'locked',
              value: {
                subnet: { id: 'subnet-1', name: 'subnet-a' },
                securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
              },
            },
          },
        },
      }),
    );

    expect(values.spec.networkAttachment).toEqual({
      value: {
        useDefaultNetwork: false,
        virtualNetwork: { id: '', name: '' },
        subnet: { id: 'subnet-1', name: 'subnet-a' },
        securityGroups: [{ id: 'sg-1', name: 'sg-web' }],
      },
      locked: true,
    });
  });
});

describe('getInitialFormValues — add-on operators', () => {
  it('keeps the complete locked catalog list read-only', () => {
    const values = getInitialFormValues(
      create(ClusterCatalogItemSchema, {
        ...clusterCatalogItemInit,
        fields: {
          addOnOperators: {
            behavior: {
              case: 'locked',
              value: { items: [{ id: 'gpu', name: 'gpu', tenant: 'shared', project: 'platform' }] },
            },
          },
        },
      }),
    );

    expect(values.spec.addOnOperators).toEqual({
      locked: true,
      value: [{ id: 'gpu', name: 'gpu', tenant: 'shared', project: 'platform' }],
    });
  });

  it('starts editable lists with defaults and an unset policy empty and editable', () => {
    const editable = getInitialFormValues(
      create(ClusterCatalogItemSchema, {
        ...clusterCatalogItemInit,
        fields: {
          addOnOperators: {
            behavior: {
              case: 'editable',
              value: { defaultValue: { items: [{ id: 'gpu', name: 'gpu' }] } },
            },
          },
        },
      }),
    );

    expect(editable.spec.addOnOperators).toEqual({
      locked: false,
      value: [{ id: 'gpu', name: 'gpu', tenant: '', project: '' }],
    });
    expect(getInitialFormValues(clusterCatalogItem).spec.addOnOperators).toEqual({
      locked: false,
      value: [],
    });
  });
});
