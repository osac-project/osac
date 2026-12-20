import type { TFunction } from 'i18next';

import { type QuotaLimit, QuotaScope, type QuotaUsageReport, ServiceTier } from '@osac/types';
import { INT64_MAX } from '@osac/ui-components/validation/number';

/** The ceiling a project limit must respect: a dimension id and its effective limit. */
export interface QuotaDimensionCeiling {
  dimension: string;
  limit: bigint;
}

/** One dimension's limit and usage as a quota table renders it. */
export interface QuotaUsageRow {
  dimension: string;
  limit: bigint;
  usage: bigint;
}

/** A quota dimension as the UI presents it. Dimension ids are backend-owned strings. */
export interface QuotaDimensionInfo {
  id: string;
  label: string;
  unit: string;
  domain: string;
  order: number;
}

/** The scope of a stored limit, tolerating records whose scope predates the field. */
export const quotaLimitScope = (limit: QuotaLimit): QuotaScope =>
  limit.spec?.scope ??
  ((limit.metadata?.project ?? '') === '' ? QuotaScope.TENANT : QuotaScope.PROJECT);

const DOMAIN_ORDER = [
  'Bare metal',
  'Clusters',
  'Compute',
  'Storage',
  'Images',
  'Networking',
] as const;

const DOMAIN_RANK = new Map<string, number>(DOMAIN_ORDER.map((domain, index) => [domain, index]));

/**
 * Dimensions the product ships today. The backend does not publish a closed
 * enum, so this is a presentation catalog: unknown dimensions still render,
 * with a humanized label derived from the id.
 */
const KNOWN_DIMENSIONS: Record<string, Omit<QuotaDimensionInfo, 'id'>> = {
  'caas.control_planes': {
    label: 'Control planes',
    unit: 'clusters',
    domain: 'Clusters',
    order: 20,
  },
  'compute.vcpus': { label: 'vCPUs', unit: 'cores', domain: 'Compute', order: 30 },
  'compute.memory_gib': { label: 'Memory', unit: 'GiB', domain: 'Compute', order: 31 },
  'storage.volumes': { label: 'Volumes', unit: 'volumes', domain: 'Storage', order: 40 },
  'storage.local.gib': { label: 'Local capacity', unit: 'GiB', domain: 'Storage', order: 41 },
  'images.count': { label: 'Uploaded images', unit: 'images', domain: 'Images', order: 50 },
  'network.external_ips': {
    label: 'Public IPs',
    unit: 'IPs',
    domain: 'Networking',
    order: 60,
  },
  'network.nat_gateways': {
    label: 'NAT gateways',
    unit: 'gateways',
    domain: 'Networking',
    order: 61,
  },
  'network.virtual_networks': {
    label: 'Virtual networks',
    unit: 'networks',
    domain: 'Networking',
    order: 62,
  },
};

const titleCase = (value: string): string =>
  value
    .split(/[-_\s]+/)
    .filter(Boolean)
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(' ');

const humanizeSegment = (value: string): string => titleCase(value.replace(/\//g, ' '));

/** Turns a backend dimension id into the label, unit and domain the UI shows. */
export const describeQuotaDimension = (id: string): QuotaDimensionInfo => {
  if (Object.hasOwn(KNOWN_DIMENSIONS, id)) {
    return { id, ...KNOWN_DIMENSIONS[id] };
  }

  if (id.startsWith('compute.gpu.')) {
    return {
      id,
      label: `GPU (${humanizeSegment(id.slice('compute.gpu.'.length))})`,
      unit: 'GPUs',
      domain: 'Compute',
      order: 32,
    };
  }

  if (id.startsWith('storage.') && id.endsWith('.gib')) {
    return {
      id,
      label: `${humanizeSegment(id.slice('storage.'.length, -'.gib'.length))} capacity`,
      unit: 'GiB',
      domain: 'Storage',
      order: 42,
    };
  }

  if (id.startsWith('bare_metal.instances.')) {
    return {
      id,
      label: `Bare metal (${humanizeSegment(id.slice('bare_metal.instances.'.length))})`,
      unit: 'hosts',
      domain: 'Bare metal',
      order: 11,
    };
  }

  const segments = id.split('.');
  return {
    id,
    label: humanizeSegment(segments.at(-1) ?? id),
    unit: 'units',
    domain: 'Other',
    order: 1000,
  };
};

const compareDimensions = (left: QuotaDimensionInfo, right: QuotaDimensionInfo): number => {
  const domainDifference =
    (DOMAIN_RANK.get(left.domain) ?? 999) - (DOMAIN_RANK.get(right.domain) ?? 999);
  if (domainDifference !== 0) {
    return domainDifference;
  }
  if (left.order !== right.order) {
    return left.order - right.order;
  }
  return left.label.localeCompare(right.label);
};

/** Merges dimension ids from any source into one stable, human-sorted list. */
export const describeQuotaDimensions = (ids: Iterable<string>): QuotaDimensionInfo[] => {
  const unique = new Set(ids);
  return [...unique].map(describeQuotaDimension).sort(compareDimensions);
};

/** The catalog the dialogs offer, so an admin can set a limit that does not exist yet. */
export const quotaDimensionCatalog = (): QuotaDimensionInfo[] =>
  describeQuotaDimensions(Object.keys(KNOWN_DIMENSIONS));

/**
 * The service tier a dimension belongs to. Storage, networking, images and
 * unknown dimensions are cross-cutting or not owned by a tier, so they stay
 * visible in every deployment. Only the tier-specific prefixes are filtered:
 * a disabled service hides its own quotas rather than showing empty rows.
 */
export const QUOTA_TIER_PREFIXES: ReadonlyArray<[tier: ServiceTier, prefix: string]> = [
  [ServiceTier.BMAAS, 'bare_metal.'],
  [ServiceTier.CAAS, 'caas.'],
  [ServiceTier.VMAAS, 'compute.'],
];

export const quotaDimensionServiceTier = (id: string): ServiceTier | undefined =>
  QUOTA_TIER_PREFIXES.find(([, prefix]) => id.startsWith(prefix))?.[0];

export const isQuotaDimensionEnabled = (
  id: string,
  enabledServices: readonly ServiceTier[],
): boolean => {
  const tier = quotaDimensionServiceTier(id);
  return tier === undefined || enabledServices.includes(tier);
};

/** Drops the dimensions of every service tier that is not enabled. */
export const filterQuotaDimensions = <T extends { id: string }>(
  dimensions: readonly T[],
  enabledServices: readonly ServiceTier[],
): T[] => dimensions.filter((dimension) => isQuotaDimensionEnabled(dimension.id, enabledServices));

export type QuotaTone = 'danger' | 'warning' | 'success' | 'info';

/** Percentage of a limit in use, or undefined when no limit applies. */
export const quotaPercent = (usage: bigint, limit: bigint): number | undefined => {
  if (limit <= 0n) {
    return undefined;
  }
  return Math.min(100, Math.round((Number(usage) / Number(limit)) * 100));
};

/** Colour band shared by every quota meter: 90% critical, 75% warning. */
export const quotaTone = (usage: bigint, limit: bigint): QuotaTone => {
  if (limit <= 0n) {
    return usage > 0n ? 'danger' : 'info';
  }
  const percent = quotaPercent(usage, limit);
  if (percent === undefined) {
    return 'info';
  }
  if (percent >= 90) {
    return 'danger';
  }
  if (percent >= 75) {
    return 'warning';
  }
  return 'success';
};

export type QuotaStatus = 'blocked' | 'over' | 'at' | 'critical' | 'near' | 'ok';

/** The one status model every quota table uses; the tone bands agree with it. */
export const quotaStatus = (usage: bigint, limit: bigint): QuotaStatus => {
  if (limit <= 0n) {
    return usage > 0n ? 'over' : 'blocked';
  }
  if (usage > limit) {
    return 'over';
  }
  if (usage === limit) {
    return 'at';
  }
  // Use the rounded percentage the meter shows, so the chip and the meter
  // cannot disagree at a band boundary.
  const percent = quotaPercent(usage, limit);
  if (percent === undefined) {
    return 'ok';
  }
  if (percent >= 90) {
    return 'critical';
  }
  if (percent >= 75) {
    return 'near';
  }
  return 'ok';
};

/**
 * The tenant and ancestor ceilings for one project: the tenant's effective
 * limits, tightened by each project above the selected one. A project limit
 * can inherit or be set below this, never above it.
 */
export const projectQuotaCeilings = (
  usage: QuotaUsageReport | undefined,
  project: string,
): Map<string, bigint> => {
  const ceilings = new Map(
    (usage?.dimensions ?? []).map((dimension) => [dimension.dimension, dimension.limit]),
  );
  const projects = usage?.projects ?? [];
  const segments = project.split('.');
  for (let index = 1; index < segments.length; index += 1) {
    const ancestorName = segments.slice(0, index).join('.');
    const ancestor = projects.find((candidate) => candidate.project === ancestorName);
    for (const dimension of ancestor?.dimensions ?? []) {
      const current = ceilings.get(dimension.dimension);
      if (current !== undefined && dimension.limit < current) {
        ceilings.set(dimension.dimension, dimension.limit);
      }
    }
  }
  return ceilings;
};

/**
 * The usage a project limit is enforced against: the project's own usage plus
 * every descendant's. A parent project covers its whole subtree.
 */
export const projectSubtreeUsage = (
  usage: QuotaUsageReport | undefined,
  project: string,
): Map<string, bigint> => {
  const totals = new Map<string, bigint>();
  const prefix = project === '' ? '' : `${project}.`;
  for (const entry of usage?.projects ?? []) {
    if (project !== '' && entry.project !== project && !entry.project.startsWith(prefix)) {
      continue;
    }
    for (const dimension of entry.dimensions) {
      totals.set(dimension.dimension, (totals.get(dimension.dimension) ?? 0n) + dimension.usage);
    }
  }
  return totals;
};

/**
 * One row per dimension for a project table: every ceiling dimension, the
 * project's own state and its subtree usage. A project with no usage yet still
 * shows what it may consume.
 */
export const projectQuotaRows = (
  usage: QuotaUsageReport | undefined,
  project: string,
): QuotaUsageRow[] => {
  const ceilings = projectQuotaCeilings(usage, project);
  const totals = projectSubtreeUsage(usage, project);
  const own = new Map(
    (usage?.projects?.find((entry) => entry.project === project)?.dimensions ?? []).map(
      (dimension) => [dimension.dimension, dimension],
    ),
  );
  return describeQuotaDimensions([...ceilings.keys(), ...own.keys(), ...totals.keys()]).map(
    (info) => {
      const ownDimension = own.get(info.id);
      return {
        dimension: info.id,
        limit: ownDimension?.limit ?? ceilings.get(info.id) ?? 0n,
        usage: totals.get(info.id) ?? 0n,
      };
    },
  );
};

/** The product-facing name of a dimension's service area. */
export const quotaDomainLabel = (t: TFunction, domain: string): string => {
  switch (domain) {
    case 'Bare metal':
      return t('Bare metal');
    case 'Clusters':
      return t('Clusters');
    case 'Compute':
      return t('Virtual machines');
    case 'Storage':
      return t('Block storage');
    case 'Images':
      return t('Images');
    case 'Networking':
      return t('Networking');
    default:
      return domain;
  }
};

export const quotaStatusLabel = (t: TFunction, usage: bigint, limit: bigint): string => {
  switch (quotaStatus(usage, limit)) {
    case 'blocked':
      return t('Blocked');
    case 'over':
      return t('Over limit');
    case 'at':
      return t('At limit');
    case 'critical':
      return t('Critical');
    case 'near':
      return t('Near limit');
    default:
      return t('OK');
  }
};

/** PatternFly progress colour for a quota tone. Shared by every quota meter. */
export const quotaProgressVariant = {
  danger: 'danger',
  warning: 'warning',
  success: 'success',
  info: undefined,
} as const;

/** PatternFly label colour for a quota tone. Shared by every quota meter. */
export const quotaToneColor = {
  danger: 'red',
  warning: 'orange',
  success: 'green',
  info: 'grey',
} as const;

/** Short stable hash so two dimension ids that normalize alike get distinct names. */
const dimensionHash = (value: string): string => {
  let hash = 2166136261;
  for (let index = 0; index < value.length; index += 1) {
    hash ^= value.charCodeAt(index);
    hash = Math.imul(hash, 16777619);
  }
  return (hash >>> 0).toString(16);
};

/**
 * A Kubernetes-safe resource name for a quota object. Mirrors the server's
 * quotaNameFromDimension budget: at most 54 characters of sanitized dimension
 * plus a dash and the 32-bit hash, so the result is never longer than 63.
 */
export const quotaResourceName = (dimension: string, suffix = ''): string => {
  const base =
    dimension
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 54)
      .replace(/-+$/g, '') || 'quota';
  return `${base}-${dimensionHash(`${dimension}${suffix}`)}`;
};

/** Largest value an int64 quota field accepts. */
export const isQuotaValue = (value: string): boolean =>
  /^\d+$/.test(value) && BigInt(value) <= INT64_MAX;
/** Formats a signed bigint delta with an explicit sign, e.g. +3 / -2. Zero carries no sign. */
export const signedQuotaDelta = (delta: bigint): string => {
  if (delta === 0n) {
    return '0';
  }
  return delta > 0n ? `+${delta.toString()}` : delta.toString();
};

/** Returns the singular unit for a value of one, otherwise the supplied unit. */
export const quotaUnitForValue = (value: bigint, unit: string): string => {
  const absolute = value < 0n ? -value : value;
  return absolute === 1n && unit.endsWith('s') ? unit.slice(0, -1) : unit;
};

/** Formats an absolute quota value with a unit that agrees with it. */
export const formatQuotaValue = (value: bigint, unit: string): string =>
  `${value.toString()} ${quotaUnitForValue(value, unit)}`;

/** Formats a signed quota delta with an explicit sign and an agreeing unit. */
export const formatSignedQuotaValue = (delta: bigint, unit: string): string =>
  `${signedQuotaDelta(delta)} ${quotaUnitForValue(delta, unit)}`;
