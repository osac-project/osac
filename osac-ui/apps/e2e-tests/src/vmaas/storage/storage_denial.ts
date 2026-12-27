/** Check a cross-tenant Connect error without exposing its response contents. */
export const assertStorageAccessDenied = (
  status: number,
  body: string,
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
    foreignIdentifiers.some((identifier) => !identifier || body.includes(identifier))
  ) {
    throw new Error(`Cross-tenant VM access was not safely denied (HTTP ${status}).`);
  }
};
