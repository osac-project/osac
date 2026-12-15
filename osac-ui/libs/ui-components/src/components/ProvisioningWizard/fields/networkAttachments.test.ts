import { describe, expect, it } from 'vitest';

import {
  clearNetworkAttachmentSelections,
  getEmptyNetworkAttachmentFormFields,
} from './networkAttachments';

describe('clearNetworkAttachmentSelections', () => {
  it('clears explicit references and preserves custom-network mode', () => {
    expect(
      clearNetworkAttachmentSelections({
        useDefaultNetwork: false,
        virtualNetwork: { id: 'vn-a', name: 'vn-a' },
        subnet: { id: 'subnet-a', name: 'subnet-a' },
        securityGroups: [{ id: 'sg-a', name: 'sg-a' }],
      }),
    ).toEqual({
      useDefaultNetwork: false,
      virtualNetwork: { id: '', name: '' },
      subnet: { id: '', name: '' },
      securityGroups: [],
    });
  });

  it('preserves tenant-default mode', () => {
    expect(clearNetworkAttachmentSelections(getEmptyNetworkAttachmentFormFields())).toEqual(
      getEmptyNetworkAttachmentFormFields(),
    );
  });
});
