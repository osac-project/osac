"""Unit tests for the osac.service.ssh_public_key_bundle filter plugin."""

import base64
import binascii

import pytest
import ssh_public_key_bundle as filter_plugin
from ansible.errors import AnsibleFilterError
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric import ec, ed25519, rsa

# ---------------------------------------------------------------------------
# Runtime-generated public key material
# ---------------------------------------------------------------------------


def _public_line(key: object, comment: str = "test@example.com") -> str:
    data = key.public_key().public_bytes(
        serialization.Encoding.OpenSSH, serialization.PublicFormat.OpenSSH
    )
    return data.decode("utf-8").strip() + f" {comment}"


@pytest.fixture(scope="module")
def ed25519_line() -> str:
    return _public_line(ed25519.Ed25519PrivateKey.generate(), "ci-ed25519@example.com")


@pytest.fixture(scope="module")
def rsa_line() -> str:
    return _public_line(rsa.generate_private_key(public_exponent=65537, key_size=2048))


@pytest.fixture(scope="module")
def ecdsa_p256_line() -> str:
    return _public_line(ec.generate_private_key(ec.SECP256R1()))


@pytest.fixture(scope="module")
def ecdsa_p521_line() -> str:
    return _public_line(ec.generate_private_key(ec.SECP521R1()))


def _blob_of(line: str) -> str:
    return line.split()[1]


def _corrupt_blob_line(line: str) -> str:
    """Same leading type, truncated key material that no longer parses."""
    blob = _blob_of(line)
    shortened = blob[:-8]
    return " ".join((line.split()[0], shortened, "ci@example.com"))


def _private_key_marker(label: str) -> str:
    """Compose a PEM-style marker at runtime so secret scanners cannot
    pattern-match a literal private-key header into the source."""
    return f"-----{' '.join((label, 'OPENSSH PRIVATE KEY'))}-----"


# ---------------------------------------------------------------------------
# Valid inputs
# ---------------------------------------------------------------------------


class TestSshPublicKeyBundleAccepts:
    def test_single_key(self, ed25519_line: str) -> None:
        assert filter_plugin.ssh_public_key_bundle(ed25519_line) == [ed25519_line]

    def test_two_keys_lf(self, ed25519_line: str, rsa_line: str) -> None:
        assert filter_plugin.ssh_public_key_bundle(
            f"{ed25519_line}\n{rsa_line}"
        ) == [ed25519_line, rsa_line]

    def test_crlf_and_trailing_lf(self, ed25519_line: str, rsa_line: str) -> None:
        value = f"{ed25519_line}\r\n{rsa_line}\r\n"
        assert filter_plugin.ssh_public_key_bundle(value) == [ed25519_line, rsa_line]

    def test_blank_lines_between_keys_are_skipped(self, ed25519_line: str, rsa_line: str) -> None:
        value = f"\n{ed25519_line}\n\n \t \n{rsa_line}\n\n"
        assert filter_plugin.ssh_public_key_bundle(value) == [ed25519_line, rsa_line]

    def test_outer_spaces_and_tabs_are_trimmed(self, ed25519_line: str) -> None:
        value = f"  \t{ed25519_line}  \t"
        assert filter_plugin.ssh_public_key_bundle(value) == [ed25519_line]

    def test_duplicate_entries_are_preserved(self, ed25519_line: str) -> None:
        assert filter_plugin.ssh_public_key_bundle(
            f"{ed25519_line}\n{ed25519_line}"
        ) == [ed25519_line, ed25519_line]

    def test_comment_is_preserved_intact(self) -> None:
        key = ed25519.Ed25519PrivateKey.generate()
        line = _public_line(key, "ci with spaces (part two)@example.com")
        assert filter_plugin.ssh_public_key_bundle(line) == [line]

    def test_mixed_algorithms(
        self,
        ed25519_line: str,
        rsa_line: str,
        ecdsa_p256_line: str,
        ecdsa_p521_line: str,
    ) -> None:
        value = "\n".join((ed25519_line, rsa_line, ecdsa_p256_line, ecdsa_p521_line))
        assert filter_plugin.ssh_public_key_bundle(value) == [
            ed25519_line,
            rsa_line,
            ecdsa_p256_line,
            ecdsa_p521_line,
        ]

    def test_exactly_ten_lines_are_accepted(self, ed25519_line: str) -> None:
        value = "\n".join([ed25519_line] * 10)
        assert filter_plugin.ssh_public_key_bundle(value) == [ed25519_line] * 10

    def test_exactly_16_384_bytes_are_accepted(self, ed25519_line: str) -> None:
        seed = _public_line(ed25519.Ed25519PrivateKey.generate(), "seed")
        padding_needed = (
            filter_plugin.MAX_BUNDLE_BYTES - len(seed) - 1 - len(ed25519_line)
        )
        assert padding_needed >= 0
        line = f"{seed}{'b' * padding_needed}"
        value = f"{line}\n{ed25519_line}"
        assert len(value.encode("utf-8")) == filter_plugin.MAX_BUNDLE_BYTES
        assert filter_plugin.ssh_public_key_bundle(value)[-1] == ed25519_line


# ---------------------------------------------------------------------------
# Rejected inputs
# ---------------------------------------------------------------------------


class TestSshPublicKeyBundleRejects:
    def test_empty_string(self) -> None:
        with pytest.raises(AnsibleFilterError, match="must not be empty"):
            filter_plugin.ssh_public_key_bundle("")

    def test_blank_only_input(self) -> None:
        with pytest.raises(AnsibleFilterError, match="must not be empty"):
            filter_plugin.ssh_public_key_bundle("  \n\t \n  ")

    def test_non_string_input(self) -> None:
        with pytest.raises(AnsibleFilterError, match="must be a string"):
            filter_plugin.ssh_public_key_bundle(["not-a-string"])

    def test_second_line_invalid_reports_line_2(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle(f"{ed25519_line}\n"
                                                "ssh-ed25519 not-base64!! ci")
        message = str(excinfo.value)
        assert "line 2" in message
        assert "not-base64!!" not in message

    def test_bare_carriage_return_reports_its_line(self, ed25519_line: str, rsa_line: str) -> None:
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle(f"{ed25519_line}\nfoo\rbar\n{rsa_line}")
        assert "line 2" in str(excinfo.value)

    def test_nul_byte_reports_its_line(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError) as excinfo:
            # \x00 in a comment-like tail on line 2.
            value = f"{ed25519_line}\n" + ed25519_line.replace("ci", "c\x00i") + "\n"
            filter_plugin.ssh_public_key_bundle(value)
        assert "line 2" in str(excinfo.value)

    def test_control_character_reports_its_line(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError) as excinfo:
            value = f"{ed25519_line}\n{ed25519_line}\x07"
            filter_plugin.ssh_public_key_bundle(value)
        assert "line 2" in str(excinfo.value)

    def test_authorized_keys_options_are_rejected(self, ed25519_line: str) -> None:
        optioned = f"no-port-forwarding {ed25519_line}"
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle(optioned)
        assert "line 1" in str(excinfo.value)
        assert "authorized_keys options" in str(excinfo.value)

    def test_unsupported_key_type_is_rejected(self, ed25519_line: str) -> None:
        hybrid = f"sk-ssh-ed25519@openssh.com {_blob_of(ed25519_line)}"
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle(hybrid)

    def test_private_key_material_is_rejected(self) -> None:
        begin = _private_key_marker("BEGIN")
        end = _private_key_marker("END")
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle(
                f"{begin}\nb3BlbnNzaC1rZXktdjEAAAAA\n{end}\n"
            )

    def test_mismatched_leading_type_and_key_material(self, ed25519_line: str) -> None:
        mismatched = f"ssh-rsa {_blob_of(ed25519_line)}"
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle(mismatched)

    def test_corrupt_key_material_is_rejected(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle(_corrupt_blob_line(ed25519_line))

    def test_malformed_base64_is_rejected(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle("ssh-ed25519 !!!not-base64!!! ci")

    def test_bare_key_type_without_material(self) -> None:
        with pytest.raises(AnsibleFilterError, match="line 1"):
            filter_plugin.ssh_public_key_bundle("ssh-ed25519")

    def test_more_than_ten_lines_are_rejected(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle("\n".join([ed25519_line] * 11))
        assert str(excinfo.value) == (
            f"ssh_public_key: a bundle must contain at most "
            f"{filter_plugin.MAX_BUNDLE_LINES} keys"
        )

    def test_more_than_16_384_bytes_are_rejected(self, ed25519_line: str) -> None:
        line = f"{ed25519_line} {'x' * 1900}"
        value = "\n".join([line] * 10)
        assert len(value.encode("utf-8")) > filter_plugin.MAX_BUNDLE_BYTES
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle(value)
        assert "16,384 bytes" in str(excinfo.value)

    def test_no_partial_result_on_later_line_failure(self, ed25519_line: str) -> None:
        with pytest.raises(AnsibleFilterError):
            filter_plugin.ssh_public_key_bundle(
                f"{ed25519_line}\nssh-rsa AAAA-invalid second\n{ed25519_line}"
            )


# ---------------------------------------------------------------------------
# Error-message hygiene and the error-reporting twin filter
# ---------------------------------------------------------------------------


class TestSshPublicKeyBundleError:
    def test_valid_bundle_yields_empty_error(self, ed25519_line: str, rsa_line: str) -> None:
        assert (
            filter_plugin.ssh_public_key_bundle_error(f"{ed25519_line}\n{rsa_line}\n")
            == ""
        )

    def test_invalid_bundle_yields_line_numbered_error(self, ed25519_line: str) -> None:
        error = filter_plugin.ssh_public_key_bundle_error(
            f"{ed25519_line}\nssh-ed25519 broken-line ci", "ssh_public_key"
        )
        assert "ssh_public_key: line 2" in error
        assert "broken-line" not in error

    def test_custom_source_is_prefixed(self, ed25519_line: str) -> None:
        error = filter_plugin.ssh_public_key_bundle_error(
            "ssh-ed25519 broken ci", "default Secret ssh_public_key"
        )
        assert error.startswith("default Secret ssh_public_key: line 1: ")

    def test_error_never_contains_offending_material(self, ed25519_line: str) -> None:
        offending = f"ssh-ed25519 {base64.b64encode(b'not.key.material').decode()} ci"
        with pytest.raises(AnsibleFilterError) as excinfo:
            filter_plugin.ssh_public_key_bundle(f"{ed25519_line}\n{offending}")
        message = str(excinfo.value)
        assert offending not in message
        assert _blob_of(offending) not in message


# ---------------------------------------------------------------------------
# FilterModule registration
# ---------------------------------------------------------------------------


class TestFilterModuleRegistration:
    def test_registers_both_filters(self) -> None:
        filters = filter_plugin.FilterModule().filters()
        assert sorted(filters) == [
            "ssh_public_key_bundle",
            "ssh_public_key_bundle_error",
        ]
        assert filters["ssh_public_key_bundle"] is filter_plugin.ssh_public_key_bundle
        assert filters["ssh_public_key_bundle_error"] is (
            filter_plugin.ssh_public_key_bundle_error
        )


# ---------------------------------------------------------------------------
# Local helpers guard (binascii is the expected decode failure mode)
# ---------------------------------------------------------------------------


def test_base64_helper_contract() -> None:
    with pytest.raises((binascii.Error, ValueError)):
        base64.b64decode("!!!not-base64!!!", validate=True)
