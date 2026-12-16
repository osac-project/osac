from __future__ import annotations

from pathlib import Path

from tests.e2e.conftest import _file_token_factory


def test_file_token_factory_rereads_the_token_file(tmp_path: Path) -> None:
    token_file = tmp_path / "token"
    token_file.write_text("token-one\n")

    factory = _file_token_factory(str(token_file))

    assert factory() == "token-one"
    token_file.write_text("token-two\n")
    assert factory() == "token-two"
