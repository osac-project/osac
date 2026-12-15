import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import {
  ClusterReferenceSchema,
  ComputeInstanceReferenceSchema,
  BareMetalInstanceReferenceSchema,
  SubnetReferenceSchema,
  VirtualNetworkReferenceSchema,
  ExternalIPReferenceSchema,
  NotificationKind,
  NotificationObjectReferenceSchema,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationObjectReference,
} from '@osac/types';

import {
  ANNOUNCEMENT_LIST_FILTER,
  ANNOUNCEMENT_TYPE_BROADCAST,
  UNREAD_INBOX_FILTER,
  announcementScopeLabel,
  notificationsListFilter,
  notificationResourcePath,
  severityInFilter,
  subscriptionDeliveriesFilter,
} from './notifications';

describe('ANNOUNCEMENT_TYPE_BROADCAST', () => {
  it('is the public broadcast type string', () => {
    expect(ANNOUNCEMENT_TYPE_BROADCAST).toBe('osac.notification.announcement.broadcast');
  });
});

describe('notificationsListFilter', () => {
  it.each([
    ['no criteria', {}, undefined],
    [
      'kind only',
      { kind: NotificationKind.ANNOUNCEMENT },
      `this.spec.kind == ${NotificationKind.ANNOUNCEMENT}`,
    ],
    [
      'severity list',
      { severity: [NotificationSeverity.WARNING, NotificationSeverity.CRITICAL] },
      `this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    ],
    [
      'state list',
      { state: [NotificationState.UNREAD] },
      `this.spec.state in [${NotificationState.UNREAD}]`,
    ],
    [
      'search contains',
      { search: 'quota' },
      'this.spec.title.contains("quota")',
    ],
    [
      'search is trimmed',
      { search: '  quota  ' },
      'this.spec.title.contains("quota")',
    ],
    [
      'whitespace-only search is ignored',
      { search: '   ' },
      undefined,
    ],
    [
      'search escapes quotes and backslashes',
      { search: 'a"b\\c' },
      'this.spec.title.contains("a\\"b\\\\c")',
    ],
    [
      'all combined into a single && string',
      {
        kind: NotificationKind.EVENT,
        severity: [NotificationSeverity.CRITICAL],
        state: [NotificationState.UNREAD, NotificationState.READ],
        search: 'quota',
      },
      `this.spec.kind == ${NotificationKind.EVENT} && this.spec.severity in [${NotificationSeverity.CRITICAL}] && this.spec.state in [${NotificationState.UNREAD}, ${NotificationState.READ}] && this.spec.title.contains("quota")`,
    ],
  ])('%s', (_name, criteria, expected) => {
    expect(notificationsListFilter(criteria)).toBe(expected);
  });
});

describe('UNREAD_INBOX_FILTER', () => {
  it('matches unread inbox items exactly', () => {
    expect(UNREAD_INBOX_FILTER).toBe(
      `this.spec.kind == ${NotificationKind.EVENT} && this.spec.state == ${NotificationState.UNREAD}`,
    );
  });
});

describe('ANNOUNCEMENT_LIST_FILTER', () => {
  it('matches announcements exactly', () => {
    expect(ANNOUNCEMENT_LIST_FILTER).toBe(
      `this.spec.kind == ${NotificationKind.ANNOUNCEMENT}`,
    );
  });
});

describe('subscriptionDeliveriesFilter', () => {
  it('matches deliveries by subscription id', () => {
    expect(subscriptionDeliveriesFilter('sub-123')).toBe(
      'this.spec.subscription.id == "sub-123"',
    );
  });

  it('escapes quotes and backslashes in the id literal', () => {
    expect(subscriptionDeliveriesFilter('a"b\\c')).toBe(
      'this.spec.subscription.id == "a\\"b\\\\c"',
    );
  });
});

describe('severityInFilter', () => {
  it('matches any of the given severities', () => {
    expect(severityInFilter([NotificationSeverity.WARNING, NotificationSeverity.CRITICAL])).toBe(
      `this.spec.severity in [${NotificationSeverity.WARNING}, ${NotificationSeverity.CRITICAL}]`,
    );
  });

  it('matches a single severity', () => {
    expect(severityInFilter([NotificationSeverity.INFO])).toBe(
      `this.spec.severity in [${NotificationSeverity.INFO}]`,
    );
  });
});

describe('notificationResourcePath', () => {
  const ref = (object: NotificationObjectReference['object']) =>
    create(NotificationObjectReferenceSchema, { object });

  it('returns /clusters/<id> for cluster refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'cluster', value: create(ClusterReferenceSchema, { id: 'cl-1' }) }),
      ),
    ).toBe('/clusters/cl-1');
  });

  it('returns /vms/<id> for compute instance refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'computeInstance', value: create(ComputeInstanceReferenceSchema, { id: 'vm-1' }) }),
      ),
    ).toBe('/vms/vm-1');
  });

  it('returns /bare-metal/<id> for bare metal instance refs', () => {
    expect(
      notificationResourcePath(
        ref({
          case: 'bareMetalInstance',
          value: create(BareMetalInstanceReferenceSchema, { id: 'bm-1' }),
        }),
      ),
    ).toBe('/bare-metal/bm-1');
  });

  it('returns /networking/subnets/<id> for subnet refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'subnet', value: create(SubnetReferenceSchema, { id: 'sn-1' }) }),
      ),
    ).toBe('/networking/subnets/sn-1');
  });

  it('returns /networking/virtual-networks/<id> for virtual network refs', () => {
    expect(
      notificationResourcePath(
        ref({
          case: 'virtualNetwork',
          value: create(VirtualNetworkReferenceSchema, { id: 'vn-1' }),
        }),
      ),
    ).toBe('/networking/virtual-networks/vn-1');
  });

  it('returns /networking/external-ips for external IP refs', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'externalIp', value: create(ExternalIPReferenceSchema, { id: 'eip-1' }) }),
      ),
    ).toBe('/networking/external-ips');
  });

  it('returns undefined when the reference is undefined', () => {
    expect(notificationResourcePath(undefined)).toBeUndefined();
  });

  it('returns undefined when the object oneof is unset', () => {
    expect(notificationResourcePath(create(NotificationObjectReferenceSchema, {}))).toBeUndefined();
  });

  it('returns undefined when the ref id is missing', () => {
    expect(
      notificationResourcePath(
        ref({ case: 'cluster', value: create(ClusterReferenceSchema, { id: '' }) }),
      ),
    ).toBeUndefined();
  });
});

describe('announcementScopeLabel', () => {
  it('maps PLATFORM to platform', () => {
    expect(announcementScopeLabel(NotificationScope.PLATFORM)).toBe('platform');
  });

  it('maps TENANT to tenant', () => {
    expect(announcementScopeLabel(NotificationScope.TENANT)).toBe('tenant');
  });

  it('returns undefined for unspecified and undefined scopes', () => {
    expect(announcementScopeLabel(NotificationScope.UNSPECIFIED)).toBeUndefined();
    expect(announcementScopeLabel(undefined)).toBeUndefined();
  });
});
