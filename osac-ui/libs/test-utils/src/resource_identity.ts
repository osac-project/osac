export interface ResourceIdentity {
  id: string;
  name: string;
  tenant: string;
  project: string;
  creationTimestamp: string;
}

export const parseResourceIdentity = (
  value: unknown,
  invalidIdentityMessage: string,
): ResourceIdentity => {
  const object = value as
    | {
        id?: unknown;
        metadata?: {
          name?: unknown;
          tenant?: unknown;
          project?: unknown;
          creationTimestamp?: unknown;
        };
      }
    | null
    | undefined;
  const metadata = object?.metadata;
  if (
    typeof object?.id !== 'string' ||
    !object.id ||
    typeof metadata?.name !== 'string' ||
    !metadata.name ||
    typeof metadata.tenant !== 'string' ||
    !metadata.tenant ||
    (metadata.project !== undefined && typeof metadata.project !== 'string') ||
    typeof metadata.creationTimestamp !== 'string' ||
    !Number.isFinite(Date.parse(metadata.creationTimestamp))
  ) {
    throw new Error(invalidIdentityMessage);
  }
  return {
    id: object.id,
    name: metadata.name,
    tenant: metadata.tenant,
    project: metadata.project ?? '',
    creationTimestamp: metadata.creationTimestamp,
  };
};
