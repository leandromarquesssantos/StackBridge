"""Smoke test confirming Python package scaffolding and parity fixtures exist."""

from pathlib import Path


def test_scaffold_ready() -> None:
    root = Path(__file__).resolve().parents[1]
    assert (root / "skills.json").is_file()
    assert (root / "tests" / "fixtures" / "parity.json").is_file()
