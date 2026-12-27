import type { TFunction } from 'i18next';

export const BARE_METAL_POWER_STATE_FILTERS = [
  'running',
  'stopped',
  'provisioning',
  'starting',
  'failing',
] as const;

export type BareMetalPowerStateFilter = (typeof BARE_METAL_POWER_STATE_FILTERS)[number];

export const isBareMetalPowerStateFilter = (value: string): value is BareMetalPowerStateFilter =>
  BARE_METAL_POWER_STATE_FILTERS.includes(value as BareMetalPowerStateFilter);

export const bareMetalPowerStateFilterLabel = (
  filter: BareMetalPowerStateFilter,
  t: TFunction,
): string => {
  switch (filter) {
    case 'running':
      return t('Running');
    case 'stopped':
      return t('Stopped');
    case 'provisioning':
      return t('Provisioning');
    case 'starting':
      return t('Starting');
    case 'failing':
      return t('Failed');
  }
};
