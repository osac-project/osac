import type { TFunction } from 'i18next';

export const getRestartDisabledReason = (t: TFunction): string =>
  t('Restart isn’t available while the VM is stopped. Use Start to power it on.');
