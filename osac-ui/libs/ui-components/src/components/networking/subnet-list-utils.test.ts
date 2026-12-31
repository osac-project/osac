import { describe, expect, it } from 'vitest';

import {
  SUBNETS_LIST_PATH,
  subnetReturnPath,
  subnetsListPath,
  virtualNetworkDetailsPath,
} from './subnet-list-utils';

describe('subnetsListPath', () => {
  it('opens the list with no network', () => {
    expect(subnetsListPath()).toBe('/networking/subnets');
    expect(subnetsListPath('')).toBe('/networking/subnets');
  });

  it('filters the list through the shared URL parameter', () => {
    expect(subnetsListPath('vn-1')).toBe('/networking/subnets?virtualNetwork=vn-1');
    expect(subnetsListPath('vn/1')).toBe('/networking/subnets?virtualNetwork=vn%2F1');
  });
});

describe('subnetReturnPath', () => {
  it('returns to the network the create started from, or to the list', () => {
    expect(subnetReturnPath()).toBe(SUBNETS_LIST_PATH);
    expect(subnetReturnPath('vn-1')).toBe(virtualNetworkDetailsPath('vn-1'));
  });
});
