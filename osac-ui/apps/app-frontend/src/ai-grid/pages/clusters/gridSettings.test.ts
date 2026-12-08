import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { toClusterView } from './clusterView';
import { labelsUpdate, settingsOf } from './gridSettings';
import { ManagedClusterSchema } from '../../gen/ai_grid/v1/managed_cluster_type_pb';

describe('AI Grid cluster settings', () => {
  it('keeps the API location label exactly as read when setting a role', () => {
    const cluster = toClusterView(
      create(ManagedClusterSchema, {
        id: 'test-cluster',
        metadata: { labels: { location: ' West ', 'other-label': ' Original ' } },
      }),
    );
    const original = settingsOf(cluster);

    expect(original.location).toBe(' West ');
    expect(labelsUpdate(cluster, { ...original, role: 'inference' })).toEqual({
      'ai-grid/role': 'inference',
      location: ' West ',
      'other-label': ' Original ',
    });
    expect(labelsUpdate(cluster, { ...original, role: 'inference', location: ' East ' })).toEqual({
      'ai-grid/role': 'inference',
      location: 'East',
      'other-label': ' Original ',
    });
  });
});
