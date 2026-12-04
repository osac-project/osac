"""Validate Kubernetes Status bodies in kubernetes.core write errors."""

import codecs
import json
import re


_WRITE_ERROR_PREFIXES = {
    "apply": "Failed to apply object: ",
    "patch": "Failed to patch object: ",
}
_MAX_BODY_LENGTH = 16 * 1024
# The Python client's body can be bytes. Accept only the escapes emitted by
# bytes.__repr__, then decode the quoted contents directly as bytes.
_BYTES_REPR = re.compile(
    r"""b(['"])(?:(?!\1|\\)[ -~]|\\(?:[\\'"tnr]|x[0-9a-f]{2}))*\1"""
)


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

    body = message[len(prefix) :]
    if len(body) > _MAX_BODY_LENGTH:
        return None, None

    body = body.strip(" \t\r\n")
    try:
        if _BYTES_REPR.fullmatch(body):
            body = codecs.escape_decode(body[2:-1].encode("ascii"))[0].decode("utf-8")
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
