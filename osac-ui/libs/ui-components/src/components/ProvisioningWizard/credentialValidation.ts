const SSH_PUBLIC_KEY_REGEX =
  /^(ssh-rsa AAAAB3NzaC1yc2|ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNT|ecdsa-sha2-nistp384 AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzOD|ecdsa-sha2-nistp521 AAAAE2VjZHNhLXNoYTItbmlzdHA1MjEAAAAIbmlzdHA1Mj|ssh-ed25519 AAAAC3NzaC1lZDI1NTE5)[0-9A-Za-z+/]+[=]{0,3}( .*)?$/;

export const isValidSshPublicKey = (value?: string): boolean => {
  if (!value) {
    return true;
  }
  return !!value.match(SSH_PUBLIC_KEY_REGEX);
};

// Registration limits mirrored from the fulfillment service's bundle
// validator: at most ten keys, 16 KiB of material.
export const SSH_KEY_BUNDLE_MAX_KEYS = 10;
export const SSH_KEY_BUNDLE_MAX_BYTES = 16 * 1024;

/**
 * Validates a `public_key` secret value that may hold several OpenSSH
 * public keys, one per line. Mirrors the server-side bundle rules:
 * CRLF line endings and blank filler lines are tolerated, every
 * non-blank line must parse as a supported key, blank-only values have
 * no keys and fail, and the server's count and size limits are enforced
 * client-side for fast feedback.
 */
export const isValidSshPublicKeyBundle = (value?: string): boolean => {
  if (!value) {
    // Emptiness is reported by the required-field checks, not here.
    return true;
  }
  if (new TextEncoder().encode(value).length > SSH_KEY_BUNDLE_MAX_BYTES) {
    return false;
  }
  const lines = value
    .split('\n')
    .map((line) => line.replace(/\r$/, '').trim())
    .filter((line) => line !== '');
  if (lines.length === 0 || lines.length > SSH_KEY_BUNDLE_MAX_KEYS) {
    return false;
  }
  return lines.every((line) => isValidSshPublicKey(line));
};
