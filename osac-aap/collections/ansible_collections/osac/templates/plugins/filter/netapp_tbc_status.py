"""Validate Kubernetes Status bodies in kubernetes.core write errors."""

import json


_WRITE_ERROR_PREFIXES = {
    "apply": "Failed to apply object: ",
    "patch": "Failed to patch object: ",
}
_MAX_BODY_LENGTH = 16 * 1024
_BYTE_ESCAPES = {
    "\\": ord("\\"),
    "'": ord("'"),
    '"': ord('"'),
    "t": ord("\t"),
    "n": ord("\n"),
    "r": ord("\r"),
}
_LOWER_HEX_DIGITS = frozenset("0123456789abcdef")


def _decode_bytes_repr(body):
    """Decode a bounded body starting with a bytes prefix and opening quote."""
    if len(body) < 3 or body[-1] != body[1]:
        raise ValueError("Incomplete bytes wrapper")

    # Consume each character once. Escapes consume a fixed number of characters
    # and the closing delimiter is kept outside the iterator.
    quote = body[1]
    chars = iter(body[2:-1])
    decoded = bytearray()
    for char in chars:
        if char != "\\":
            if char == quote or not " " <= char <= "~":
                raise ValueError("Invalid bytes wrapper character")
            decoded.append(ord(char))
            continue

        escape = next(chars, None)
        if escape == "x":
            high, low = next(chars, None), next(chars, None)
            if high not in _LOWER_HEX_DIGITS or low not in _LOWER_HEX_DIGITS:
                raise ValueError("Invalid bytes hex escape")
            decoded.append(int(high + low, 16))
        else:
            byte = _BYTE_ESCAPES.get(escape)
            if byte is None:
                raise ValueError("Invalid bytes escape")
            decoded.append(byte)
    return decoded.decode("utf-8")


def _unique_object(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError("Duplicate JSON key")
    return result


def _invalid_constant(_value):
    raise ValueError("Invalid JSON constant")


def write_error_status(message, operation):
    """Return only the status code and reason from a validated failure body."""
    prefix = _WRITE_ERROR_PREFIXES.get(operation)
    if prefix is None or not isinstance(message, str) or not message.startswith(prefix):
        return None, None

    if len(message) - len(prefix) > _MAX_BODY_LENGTH:
        return None, None

    body = message[len(prefix) :].strip(" \t\r\n")
    try:
        if body.startswith(("b'", 'b"')):
            body = _decode_bytes_repr(body)
        status = json.loads(
            body, object_pairs_hook=_unique_object, parse_constant=_invalid_constant
        )
    except (ValueError, RecursionError):
        return None, None

    if (
        not isinstance(status, dict)
        or status.get("apiVersion") != "v1"
        or status.get("kind") != "Status"
        or status.get("status") != "Failure"
    ):
        return None, None

    code = status.get("code")
    reason = status.get("reason")
    return (
        code if type(code) is int and 400 <= code <= 599 else None,
        reason if isinstance(reason, str) else None,
    )


def is_tbc_write_conflict(result, operation):
    return result.get("reason") == "Conflict" or write_error_status(
        result.get("msg"), operation
    ) == (409, "Conflict")


class FilterModule:
    def filters(self):
        return {"is_tbc_write_conflict": is_tbc_write_conflict}
