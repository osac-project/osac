export type InstanceTypeLifecycleState = 'Unspecified' | 'Active' | 'Deprecated' | 'Obsolete';
export type InstanceTypeLifecycleMenuAction = 'Deprecate' | 'Obsolete' | 'Reactivate' | 'Delete';

export const instanceTypeLifecycleActionsByState: Record<
  InstanceTypeLifecycleState,
  readonly InstanceTypeLifecycleMenuAction[]
> = {
  Unspecified: ['Deprecate', 'Obsolete', 'Reactivate'],
  Active: ['Deprecate', 'Obsolete'],
  Deprecated: ['Obsolete', 'Reactivate'],
  Obsolete: ['Deprecate', 'Reactivate', 'Delete'],
};
