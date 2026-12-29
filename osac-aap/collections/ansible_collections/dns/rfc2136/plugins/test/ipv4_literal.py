"""Test for an IPv4 address string accepted by the RFC 2136 driver."""

from ipaddress import IPv4Address


def ipv4_literal(value):
    if not isinstance(value, str):
        return False
    try:
        IPv4Address(value)
    except ValueError:
        return False
    return True


class TestModule:
    def tests(self):
        return {"ipv4_literal": ipv4_literal}
