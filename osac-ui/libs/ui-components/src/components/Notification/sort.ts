import type { Notification } from '@osac/types';

import { toDate } from '../Primitives/protoTimestamp';

export const createdMs = (notification: Pick<Notification, 'metadata'>): number =>
  toDate(notification.metadata?.creationTimestamp)?.getTime() ?? 0;

/** Newest-first comparator for notification rows with nanosecond precision. */
export const compareCreationTimestampDesc = <T extends Pick<Notification, 'metadata'>>(
  a: T,
  b: T,
): number => createdMs(b) - createdMs(a);

export const sortNewestFirst = <T extends Pick<Notification, 'metadata'>>(
  items: readonly T[],
): T[] => [...items].sort(compareCreationTimestampDesc);
