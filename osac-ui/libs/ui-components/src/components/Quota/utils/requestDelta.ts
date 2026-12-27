import type { QuotaLimitRequest } from '@osac/types';

/**
 * Annotation carrying the delta between the tenant's effective limit and the
 * requested limit, sampled when the request is created. Post-approval the
 * effective limit equals the requested value, so the live delta collapses to
 * zero; the snapshot keeps the row honest about what was asked for.
 */
export const REQUESTED_DELTA_ANNOTATION = 'osac.openshift.io/requested-delta';

/**
 * Reads the request-time delta snapshot, or undefined if absent/unparseable.
 * This annotation is client-supplied: use it only as a display hint, never as
 * authoritative evidence of what the requester originally asked for.
 */
export const storedRequestDelta = (
  request: Pick<QuotaLimitRequest, 'metadata'>,
): bigint | undefined => {
  const raw = request.metadata?.annotations?.[REQUESTED_DELTA_ANNOTATION];
  if (!raw) {
    return undefined;
  }
  try {
    return BigInt(raw);
  } catch {
    return undefined;
  }
};
