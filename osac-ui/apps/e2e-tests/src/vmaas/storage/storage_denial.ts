/**
 * Assert that a cross-tenant Connect response is a safe denial (OSAC-9313).
 *
 * Safe means HTTP 403 `permission_denied` or HTTP 404 `not_found`: the body
 * must be a Connect error object, it must not carry an `object` payload, and
 * no foreign identifier may appear anywhere in it. A 404 message may echo the
 * identifier the caller itself supplied — `requestedId` must be one of the
 * `foreignIdentifiers` — because a not-found reply repeats what was asked
 * for and nothing more. Anything else fails, including bodies that cannot be
 * parsed at all.
 */
export const assertStorageAccessDenied = (
  status: number,
  body: string,
  requestedId: string,
  foreignIdentifiers: string[],
): void => {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    throw new Error(`Cross-tenant response was not a Connect error (HTTP ${status}).`);
  }
  if (
    typeof parsed !== 'object' ||
    parsed === null ||
    Array.isArray(parsed) ||
    'object' in parsed ||
    !('code' in parsed) ||
    !(
      (status === 403 && parsed.code === 'permission_denied') ||
      (status === 404 && parsed.code === 'not_found')
    ) ||
    !requestedId ||
    !foreignIdentifiers.includes(requestedId)
  ) {
    throw new Error(`Cross-tenant access was not safely denied (HTTP ${status}).`);
  }

  const fields: Record<string, unknown> = { ...parsed };
  // A not-found message may echo the ID supplied by the requesting tenant.
  if (status === 404 && fields.message === `object with identifier '${requestedId}' not found`) {
    delete fields.message;
  }
  const remaining = JSON.stringify(fields);
  if (foreignIdentifiers.some((identifier) => !identifier || remaining.includes(identifier))) {
    throw new Error(`Cross-tenant access was not safely denied (HTTP ${status}).`);
  }
};
