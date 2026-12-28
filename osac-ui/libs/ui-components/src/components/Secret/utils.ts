import { create } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';

import {
  type Secret as PublicSecret,
  SecretSchema as PublicSecretSchema,
  SecretType as PublicSecretType,
  SecretType,
} from '@osac/types';
import { type Secret as PrivateSecret } from '@osac/types/private';

export const privateSecretToPublicSecret = (secret: PrivateSecret): PublicSecret =>
  create(PublicSecretSchema, {
    id: secret.id,
    metadata: secret.metadata
      ? {
          creationTimestamp: secret.metadata.creationTimestamp,
          deletionTimestamp: secret.metadata.deletionTimestamp,
          creator: secret.metadata.creator,
          tenant: secret.metadata.tenant,
          name: secret.metadata.name,
          labels: secret.metadata.labels,
          annotations: secret.metadata.annotations,
          version: secret.metadata.version,
          project: secret.metadata.project,
          description: secret.metadata.description,
        }
      : undefined,
    data: secret.data,
    type: secret.type as PublicSecretType,
  });

export const TYPE_FILTER_VALUES = [
  'kubeconfig',
  'opaque',
  'pullsecret',
  'sshpublickey',
  'userdata',
  'value',
  'breakglass',
  'windows',
] as const;
export type TypeFilterValue = (typeof TYPE_FILTER_VALUES)[number];

export const TYPE_PARAM = 'type';
export const isTypeFilterValue = (value: string): value is TypeFilterValue =>
  TYPE_FILTER_VALUES.includes(value as TypeFilterValue);

export const TYPE_FILTER_TO_ENUM: Record<TypeFilterValue, SecretType> = {
  kubeconfig: SecretType.KUBECONFIG,
  opaque: SecretType.OPAQUE,
  pullsecret: SecretType.PULL_SECRET,
  sshpublickey: SecretType.SSH_PUBLIC_KEY,
  userdata: SecretType.USER_DATA,
  value: SecretType.VALUE,
  breakglass: SecretType.BREAKGLASS_CREDENTIAL,
  windows: SecretType.WINDOWS_USER_DATA,
};

export const getSecretType = (t: TFunction): Record<SecretType, string> => {
  return {
    [SecretType.UNSPECIFIED]: t('Unspecified'),
    [SecretType.KUBECONFIG]: t('Kubeconfig'),
    [SecretType.OPAQUE]: t('Opaque'),
    [SecretType.PULL_SECRET]: t('Pull secret'),
    [SecretType.USER_DATA]: t('User data'),
    [SecretType.VALUE]: t('Value'),
    [SecretType.SSH_PUBLIC_KEY]: t('SSH public key'),
    [SecretType.SERVICE_ACCOUNT_CREDENTIAL]: t('Service account credential'),
    [SecretType.WINDOWS_USER_DATA]: t('Windows user data'),
    [SecretType.BREAKGLASS_CREDENTIAL]: t('Breakglass credential'),
  };
};

export const getSecretTypeDataKeys = (type: SecretType): string | undefined => {
  switch (type) {
    case SecretType.PULL_SECRET:
      return '.dockerconfigjson';
    case SecretType.KUBECONFIG:
      return 'kubeconfig';
    case SecretType.USER_DATA:
    case SecretType.WINDOWS_USER_DATA:
      return 'userdata';
    case SecretType.VALUE:
      return 'value';
    case SecretType.SSH_PUBLIC_KEY:
      return 'public_key';
    default:
      return undefined;
  }
};

export const downloadSecretBytes = (bytes: Uint8Array, filename: string) => {
  const blobBytes = new ArrayBuffer(bytes.byteLength);
  new Uint8Array(blobBytes).set(bytes);
  const url = URL.createObjectURL(new Blob([blobBytes], { type: 'application/octet-stream' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = filename;
  document.body.appendChild(link);
  link.click();
  document.body.removeChild(link);
  URL.revokeObjectURL(url);
};
