import type { TFunction } from 'i18next';

import { BareMetalInstanceSecureBootIntention } from '@osac/types';

export const formatSecureBootIntention = (
  value: BareMetalInstanceSecureBootIntention,
  t: TFunction,
): string => {
  switch (value) {
    case BareMetalInstanceSecureBootIntention.DISABLED:
      return t('Disabled');
    case BareMetalInstanceSecureBootIntention.REQUIRED:
      return t('Required');
    case BareMetalInstanceSecureBootIntention.PREFERRED:
      return t('Preferred');
    case BareMetalInstanceSecureBootIntention.UNSPECIFIED:
    default:
      return t('Unspecified');
  }
};

export const formatSecureBootRequested = (value: boolean | undefined, t: TFunction): string => {
  if (value === undefined) {
    return t('Not available');
  }
  return value ? t('Yes') : t('No');
};

export const secureBootIntentionOptions = (
  t: TFunction,
): Array<{ value: BareMetalInstanceSecureBootIntention; label: string }> => [
  {
    value: BareMetalInstanceSecureBootIntention.PREFERRED,
    label: t('Preferred'),
  },
  {
    value: BareMetalInstanceSecureBootIntention.DISABLED,
    label: t('Disabled'),
  },
  {
    value: BareMetalInstanceSecureBootIntention.REQUIRED,
    label: t('Required'),
  },
];
