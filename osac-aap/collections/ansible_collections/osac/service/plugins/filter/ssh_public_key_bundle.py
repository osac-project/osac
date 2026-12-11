"""Normalize and validate OpenSSH public-key bundles.

A selected SSH public-key value is either one authorized OpenSSH public key
or an LF-separated bundle of them, one key per line. The ``ssh_public_key_bundle``
filter normalizes such a value into the list of its intact valid lines and the
``ssh_public_key_bundle_error`` twin reports only a line-numbered error string,
for use in tasks that must not echo key material.

Rules (shared with the fulfillment Go validator):
- the raw value is at most MAX_BUNDLE_BYTES bytes;
- at most MAX_BUNDLE_LINES nonblank lines;
- LF and CRLF line endings, outer spaces/tabs trimmed, blank lines skipped;
- order and trailing comments are preserved, including duplicates;
- bare CR, NUL and other control characters (besides tab and line endings)
  are rejected;
- each line must be a plain RSA, Ed25519 or NIST ECDSA P-256/384/521 key
  without authorized_keys options; the leading key type must match the key
  material and the material must parse;
- failures identify the offending line number, never the line contents.
"""

import base64
import binascii

from ansible.errors import AnsibleFilterError
from cryptography.hazmat.primitives.serialization import load_ssh_public_key

# Raw value cap and per-bundle key count cap.
MAX_BUNDLE_BYTES = 16_384
MAX_BUNDLE_LINES = 10

# Plain public key types accepted in bundles. Hardware-backed (sk-*), DSA and
# certificate types are intentionally unsupported, and authorized_keys options
# before the key type are rejected.
ALLOWED_KEY_TYPES = (
    "ssh-rsa",
    "ssh-ed25519",
    "ecdsa-sha2-nistp256",
    "ecdsa-sha2-nistp384",
    "ecdsa-sha2-nistp521",
)


def _rejected(source: str, line: int, reason: str) -> AnsibleFilterError:
    return AnsibleFilterError(
        f"{source}: line {line}: invalid OpenSSH public key: {reason}"
    )


def _embedded_blob_type(blob: bytes) -> str | None:
    """Read the SSH wire-format key-type string embedded in the key blob."""
    if len(blob) < 4:
        return None
    length = int.from_bytes(blob[:4], "big")
    if length == 0 or len(blob) < 4 + length:
        return None
    try:
        return blob[4 : 4 + length].decode("ascii")
    except UnicodeDecodeError:
        return None


def _validate_line(source: str, line: int, trimmed: str) -> None:
    tokens = trimmed.split()
    if not tokens or tokens[0] not in ALLOWED_KEY_TYPES:
        raise _rejected(
            source,
            line,
            "authorized_keys options and unsupported key types are not allowed",
        )
    if len(tokens) < 2:
        raise _rejected(source, line, "missing key material")
    key_type = tokens[0]
    blob_b64 = tokens[1]
    try:
        blob = base64.b64decode(blob_b64, validate=True)
    except (binascii.Error, ValueError):
        raise _rejected(source, line, "malformed base64 key material") from None
    if _embedded_blob_type(blob) != key_type:
        raise _rejected(source, line, "key type does not match its key material")
    try:
        load_ssh_public_key(f"{key_type} {blob_b64}".encode("ascii"))
    except (ValueError, TypeError):
        raise _rejected(
            source, line, "key material does not parse as a valid OpenSSH public key"
        ) from None


def _has_control_characters(text: str) -> bool:
    return any(
        (ord(char) < 0x20 and char != "\t") or ord(char) == 0x7F for char in text
    )


def ssh_public_key_bundle(value: object, source: str = "ssh_public_key") -> list[str]:
    """Normalize a public key or bundle into its list of intact valid lines."""
    if not isinstance(value, str):
        raise AnsibleFilterError(f"{source}: SSH public key value must be a string")
    if not value.strip(" \t\r\n"):
        raise AnsibleFilterError(f"{source}: SSH public key value must not be empty")
    if len(value.encode("utf-8")) > MAX_BUNDLE_BYTES:
        raise AnsibleFilterError(
            f"{source}: value exceeds the {MAX_BUNDLE_BYTES:,} bytes limit"
        )

    normalized = value.replace("\r\n", "\n")
    lines = []
    for line_number, raw_line in enumerate(normalized.split("\n"), start=1):
        if "\r" in raw_line:
            raise _rejected(source, line_number, "bare carriage return is not allowed")
        if _has_control_characters(raw_line):
            raise _rejected(source, line_number, "control characters are not allowed")
        trimmed = raw_line.strip(" \t")
        if not trimmed:
            continue
        _validate_line(source, line_number, trimmed)
        lines.append(trimmed)

    if not lines:
        raise AnsibleFilterError(f"{source}: SSH public key value must not be empty")
    if len(lines) > MAX_BUNDLE_LINES:
        raise AnsibleFilterError(
            f"{source}: a bundle must contain at most {MAX_BUNDLE_LINES} keys"
        )
    return lines


def ssh_public_key_bundle_error(value: object, source: str = "ssh_public_key") -> str:
    """Return '' when the value is a valid bundle, else its line-numbered error."""
    try:
        ssh_public_key_bundle(value, source)
    except AnsibleFilterError as err:
        return str(err)
    return ""


class FilterModule:
    """Register the SSH public-key bundle filters."""

    def filters(self) -> dict[str, object]:
        return {
            "ssh_public_key_bundle": ssh_public_key_bundle,
            "ssh_public_key_bundle_error": ssh_public_key_bundle_error,
        }
