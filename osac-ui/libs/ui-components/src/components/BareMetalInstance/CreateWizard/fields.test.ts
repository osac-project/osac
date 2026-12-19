import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import {
  BareMetalInstanceCatalogItemSchema,
  BareMetalInstanceSecureBootIntention,
} from '@osac/types';

import { createEmptyBareMetalInstanceValues, getBareMetalInstanceInitialValues } from './fields';

describe('getBareMetalInstanceInitialValues', () => {
  it('defaults Secure Boot to Preferred for list and catalog entry paths', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, { id: 'catalog-bm-1' });

    expect(createEmptyBareMetalInstanceValues().spec.secureBoot).toBe(
      BareMetalInstanceSecureBootIntention.PREFERRED,
    );
    expect(getBareMetalInstanceInitialValues(catalogItem).spec.secureBoot).toBe(
      BareMetalInstanceSecureBootIntention.PREFERRED,
    );
  });

  it('leaves the guest OS family undefined until the disk image field initializes it', () => {
    expect(createEmptyBareMetalInstanceValues().spec.guestOsFamily).toBeUndefined();
    expect(getBareMetalInstanceInitialValues().spec.guestOsFamily).toBeUndefined();
  });

  it('loads an editable user data source default', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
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

    const values = getBareMetalInstanceInitialValues(catalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'secret', inline: '', secret: 'catalog-user-data' },
      locked: false,
    });
  });

  it('loads a locked inline user data source and prevents overrides', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
      fields: {
        userDataSource: {
          behavior: {
            case: 'locked',
            value: { source: { case: 'inline', value: '#cloud-config' } },
          },
        },
      },
    });

    const values = getBareMetalInstanceInitialValues(catalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'inline', inline: '#cloud-config', secret: '' },
      locked: true,
    });
  });

  it('loads a locked catalog disk image into the wizard', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
      fields: {
        diskImage: {
          behavior: {
            case: 'locked',
            value: { id: 'disk-image-rhel', name: 'rhel' },
          },
        },
      },
    });

    expect(getBareMetalInstanceInitialValues(catalogItem).spec.diskImage).toEqual({
      value: { id: 'disk-image-rhel', name: 'rhel' },
      locked: true,
    });
  });

  it('loads an editable catalog disk image default into the wizard', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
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
    });

    expect(getBareMetalInstanceInitialValues(catalogItem).spec.diskImage).toEqual({
      value: { id: 'disk-image-fedora', name: 'fedora' },
      locked: false,
    });
  });

  it('loads an editable catalog user-data default into the wizard', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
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
    });

    const values = getBareMetalInstanceInitialValues(catalogItem);

    expect(values.spec.userData).toEqual({
      value: { source: 'inline', inline: '#cloud-config\nruncmd: []', secret: '' },
      locked: false,
    });
  });

  it('loads locked catalog network attachments into the wizard', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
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
    });

    const { networkAttachment } = getBareMetalInstanceInitialValues(catalogItem).spec;

    expect(networkAttachment.locked).toBe(true);
    expect(networkAttachment.value.useDefaultNetwork).toBe(false);
    expect(networkAttachment.value.subnet).toEqual({
      id: 'subnet-1',
      name: 'subnet-a',
    });
    expect(networkAttachment.value.securityGroups).toEqual([{ id: 'sg-1', name: 'sg-web' }]);
  });

  it('loads locked auto external IP independently of network attachments', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
      fields: {
        autoExternalIpAttachment: {
          behavior: {
            case: 'locked',
            value: true,
          },
        },
      },
    });

    const values = getBareMetalInstanceInitialValues(catalogItem);

    expect(values.spec.networkAttachment.locked).toBe(false);
    expect(values.spec.networkAttachment.value.useDefaultNetwork).toBe(true);
    expect(values.spec.autoExternalIpAttachment).toEqual({ value: true, locked: true });
  });

  it('loads an editable catalog network attachment default into the wizard', () => {
    const catalogItem = create(BareMetalInstanceCatalogItemSchema, {
      id: 'catalog-bm-1',
      fields: {
        networkAttachments: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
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
      },
    });

    const { networkAttachment } = getBareMetalInstanceInitialValues(catalogItem).spec;

    expect(networkAttachment.locked).toBe(false);
    expect(networkAttachment.value.useDefaultNetwork).toBe(false);
    expect(networkAttachment.value.subnet).toEqual({
      id: 'subnet-1',
      name: 'subnet-a',
    });
    expect(networkAttachment.value.securityGroups).toEqual([{ id: 'sg-1', name: 'sg-web' }]);
  });
});
