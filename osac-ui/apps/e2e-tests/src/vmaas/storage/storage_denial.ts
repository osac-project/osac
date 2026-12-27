/** Check a cross-tenant Connect error without exposing its response contents. */
export const assertStorageAccessDenied = (
  status: number,
  body: string,
  requestedVmId: string,
  foreignIdentifiers: string[],
): void => {
  let parsed: unknown;
  try {
    parsed = JSON.parse(body);
  } catch {
    throw new Error(`Cross-tenant VM response was not a Connect error (HTTP ${status}).`);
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
    !requestedVmId ||
    !foreignIdentifiers.includes(requestedVmId)
  ) {
    throw new Error(`Cross-tenant VM access was not safely denied (HTTP ${status}).`);
  }

  const fields: Record<string, unknown> = { ...parsed };
  // A not-found message may echo the ID supplied by the requesting tenant.
  if (status === 404 && fields.message === `object with identifier '${requestedVmId}' not found`) {
    delete fields.message;
  }
  const remaining = JSON.stringify(fields);
  if (foreignIdentifiers.some((identifier) => !identifier || remaining.includes(identifier))) {
    throw new Error(`Cross-tenant VM access was not safely denied (HTTP ${status}).`);
  }
};
