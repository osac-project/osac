import type { Notification } from '@osac/types';

export const createdMs = (notification: Pick<Notification, 'metadata'>): number => {
  const seconds = notification.metadata?.creationTimestamp?.seconds;
  return seconds === undefined ? 0 : Number(seconds) * 1000;
};

/**
 * Newest-first comparator for notification rows.
 *
 * The public list endpoint ignores the `order` request field and the DAO always
 * pages by internal id (uuid v7 == creation order ascending), so callers that want
 * creation-time order sort client-side.
 */
export const compareCreationTimestampDesc = <T extends Pick<Notification, 'metadata'>>(
  a: T,
  b: T,
): number => createdMs(b) - createdMs(a);

export const sortNewestFirst = <T extends Pick<Notification, 'metadata'>>(
  items: readonly T[],
): T[] => [...items].sort(compareCreationTimestampDesc);
