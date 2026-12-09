"""Согласованность docs/support/contract.json с кодом.

Контракт — не декорация: если в ``initial_state()`` появилась секция, а в
контракте её нет (или наоборот), сторонний агент прочитает отчёт неправильно.
Тесты держат эти два источника вместе.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
LIB = REPO_ROOT / "lib"
if str(LIB) not in sys.path:
    sys.path.insert(0, str(LIB))

from omavpn_core import diagnose, support  # noqa: E402
from omavpn_core.state import initial_state  # noqa: E402

CONTRACT_PATH = REPO_ROOT / "docs" / "support" / "contract.json"
LEVELS = {"read_only", "needs_confirmation", "forbidden"}


def load_contract() -> dict:
    return json.loads(CONTRACT_PATH.read_text(encoding="utf-8"))


def test_contract_state_matches_initial_state() -> None:
    contract = load_contract()
    state = initial_state()
    assert set(contract["state"]["top_level"]) == set(state)
    for section, keys in contract["state"]["sections"].items():
        assert isinstance(state[section], dict), section
        assert set(keys) == set(state[section]), section


def test_every_real_action_is_classified() -> None:
    contract = load_contract()
    classified = contract["actions"]["classification"]
    handled = set(contract["rpc"]["read"]) | set(contract["rpc"]["mutate"]) | {"restart_agent"}
    assert handled <= set(classified), handled - set(classified)
    for action, row in classified.items():
        assert row["level"] in LEVELS, action
        assert str(row.get("note", "")).strip(), action


def test_read_methods_are_read_only() -> None:
    contract = load_contract()
    classified = contract["actions"]["classification"]
    for action in contract["rpc"]["read"]:
        assert classified[action]["level"] == "read_only", action


def test_fix_actions_from_diagnose_are_classified() -> None:
    contract = load_contract()
    classified = contract["actions"]["classification"]
    for action in diagnose.FIX_LABELS:
        assert action in classified, action
        assert classified[action]["level"] != "forbidden", action


def test_restart_agent_requires_confirmation() -> None:
    contract = load_contract()
    row = contract["actions"]["restart_agent"]
    assert row["level"] == "needs_confirmation"
    assert row["requires_confirmation"] is True
    assert tuple(row["argv"]) == support.RESTART_ARGV
    assert row["command"] == "systemctl --user restart omavpn-agent.service"


def test_suggestion_specs_never_use_forbidden_actions() -> None:
    contract = load_contract()
    classified = contract["actions"]["classification"]
    for action in support._SUGGESTION_SPECS:
        assert action in classified, action
        assert classified[action]["level"] == "needs_confirmation", action


def test_contract_units_match_code() -> None:
    contract = load_contract()
    units = set(contract["components"]["units"].values())
    assert units == set(support.SUPPORTED_UNITS)


def test_contract_program_version_matches_package() -> None:
    contract = load_contract()
    from omavpn_core import __version__

    assert contract["program"]["version"] == __version__


def test_report_top_level_matches_contract() -> None:
    contract = load_contract()
    report = support.build_report(collect=False)
    assert set(contract["report"]["top_level"]) == set(report)
    for key in contract["report"]["meta_keys"]:
        assert key in report["meta"]
