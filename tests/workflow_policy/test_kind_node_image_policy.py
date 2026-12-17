"""Protect the operator integration step's Kind node image pin."""

import re
import shlex
from collections.abc import Iterator
from pathlib import Path
from posixpath import join, normpath

import pytest
import yaml

ROOT = Path(__file__).resolve().parents[2]
MAKE_FLAGS = {"MAKEFLAGS", "GNUMAKEFLAGS"}
PROTECTED_ENV = MAKE_FLAGS | {"KIND_NODE_IMAGE"}
ASSIGNMENT = re.compile(r"\s*([A-Za-z_][A-Za-z0-9_]*)\s*([:+?!]*=)\s*(.*)")
# Recognize only options that affect this check. Other Make flags need no interpretation.
SHORT_PREFIX = r"-[bBmdeikLprRsSw]*"
BLOCKED_SHORT_MAKE_OPTION = re.compile(rf"{SHORT_PREFIX}[Efhnoqtv]")
BLOCKED_LONG_MAKE_OPTIONS = (
    "eval",
    "file",
    "makefile",
    "help",
    "just-print",
    "dry-run",
    "recon",
    "question",
    "touch",
    "version",
    "old-file",
    "assume-old",
)
DIRECTORY_OPTION = re.compile(rf"(?:{SHORT_PREFIX}C|--directory(?:=|$))(.*)")
OTHER_OPTION_VALUE = re.compile(rf"{SHORT_PREFIX}[IW]|--(?:include-dir|what-if|new-file|assume-new)")


def _commands(script: str) -> Iterator[list[str]]:
    """Read simple commands separated by newlines, semicolons or &&."""
    for line in script.replace("\\\n", "").splitlines():
        lexer = shlex.shlex(line, posix=True, punctuation_chars=";&|")
        lexer.whitespace_split = True
        words = []
        for token in lexer:
            if re.fullmatch(r"[;&|]+", token):
                assert token in {";", "&&"}, "Expected a simple installer script"
                if words:
                    yield words
                    words = []
            else:
                words.append(token)
        if words:
            yield words


def _assignments(words: list[str]) -> dict[str, str]:
    values = {}
    for word in words:
        if match := ASSIGNMENT.fullmatch(word):
            name, operator, value = match.groups()
            assert name not in PROTECTED_ENV, f"Installer command must not override {name}"
            if name in {"PLATFORM", "PROFILE"}:
                assert operator in {"=", ":=", "::=", ":::="}, f"Expected a literal {name} assignment"
                values[name] = value
    return values


def _make_operands(arguments: list[str], directory: str) -> tuple[str, list[str]]:
    words = iter(arguments)
    operands = []
    for word in words:
        if word.startswith("--"):
            name = word[2:].partition("=")[0]
            # GNU Make accepts unambiguous prefixes. Reject any prefix of a blocked option.
            blocked = bool(name) and any(option.startswith(name) for option in BLOCKED_LONG_MAKE_OPTIONS)
        else:
            blocked = BLOCKED_SHORT_MAKE_OPTION.match(word) is not None
        assert not blocked, f"Installer Make option changes recipe execution: {word}"
        if option := DIRECTORY_OPTION.fullmatch(word):
            path = option[1] or ("" if word == "--directory=" else next(words, ""))
            assert path, "Make directory option needs a path"
            directory = normpath(join(directory, path))
        elif OTHER_OPTION_VALUE.fullmatch(word):
            # A file or include path named install-infra is not a goal.
            next(words, None)
        elif not word.startswith("-"):
            operands.append(word)
    return directory, operands


@pytest.mark.parametrize(
    "option",
    ["--dry-r", "--dry-run", "--just-p", "--just-print", "--makef=other.mk", "--makefile=other.mk", "--assume"],
)
def test_make_operands_rejects_recipe_changing_long_options(option: str) -> None:
    with pytest.raises(AssertionError, match="Installer Make option changes recipe execution"):
        _make_operands(["-C", "osac-installer", option, "install-infra"], ".")


@pytest.mark.parametrize(
    "options", [[], ["--debug=v", "--jobs=2", "--output-sync=line"], ["--what-if=--dry-r", "--assume-new=--makef"]]
)
def test_make_operands_accepts_ordinary_options(options: list[str]) -> None:
    assert _make_operands(["-C", "osac-installer", *options, "install-infra"], ".") == (
        "osac-installer",
        ["install-infra"],
    )


def test_operator_infrastructure_uses_pinned_kind_image() -> None:
    workflow = yaml.safe_load((ROOT / ".github/workflows/tests.yml").read_text())
    assert "KIND_NODE_IMAGE" not in (workflow.get("env") or {})
    for job in workflow["jobs"].values():
        assert "KIND_NODE_IMAGE" not in (job.get("env") or {})

    pinned_steps = [
        (job, step)
        for job in workflow["jobs"].values()
        for step in job.get("steps", [])
        if "KIND_NODE_IMAGE" in (step.get("env") or {})
    ]
    assert len(pinned_steps) == 1, "Only the operator infrastructure step should set KIND_NODE_IMAGE"
    job, step = pinned_steps[0]
    assert step.get("if") == "inputs.kind == 'it-osac-operator'"
    for scope in (workflow, job, step):
        assert not MAKE_FLAGS.intersection(scope.get("env") or {}), "Installer must use the default Make flags"

    # Check literal commands and paths only. Shell control flow and expansions are outside this check.
    directory = "."
    for scope in (workflow, job):
        run_defaults = (scope.get("defaults") or {}).get("run") or {}
        directory = run_defaults.get("working-directory") or directory
    directory = normpath(step.get("working-directory") or directory)
    found = False
    for words in _commands(step.get("run") or ""):
        first = next(
            (i for i, word in enumerate(words) if word != "env" and not re.match(r"[A-Za-z_][A-Za-z0-9_]*=", word)),
            len(words),
        )
        values = _assignments(words[:first])
        if first == len(words):
            continue
        name, *args = words[first:]
        if name in {"export", "readonly", "declare", "typeset"}:
            _assignments(args)
        elif name == "unset":
            assert not PROTECTED_ENV.intersection(args)
        elif name == "cd":
            assert len(args) == 1, "Expected a literal installer directory"
            directory = normpath(join(directory, args[0]))
        elif name == "make":
            make_dir, operands = _make_operands(args, directory)
            values.update(_assignments(operands))
            if "install-infra" in operands:
                assert make_dir == "osac-installer"
                assert values.get("PLATFORM") == "kind"
                assert values.get("PROFILE") == "dev"
                found = True
    assert found, "Expected a Make install-infra invocation in osac-installer"

    image = step["env"]["KIND_NODE_IMAGE"]
    assert isinstance(image, str)
    assert re.fullmatch(r"quay\.io/osac-project/kind-node:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}@sha256:[0-9a-f]{64}", image)
