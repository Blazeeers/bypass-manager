"""Состояние zapret2 в пакете omavpn_core: чтение фаз, пустое/битое состояние.

Модуль только читает два файла (системный ``key=value`` и пользовательский
JSON-кэш), поэтому тесты не запускают shell-часть: пишем файлы в песочницу и
проверяем снимок. ``describe`` обязан не бросать ни на чём — им пользуются
updater и панель.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from omavpn_core import paths, zapret2


def _state_dir(tmp_path: Path, monkeypatch) -> Path:
    directory = tmp_path / "etc-omavpn"
    directory.mkdir()
    monkeypatch.setenv("ZAPRET2_STATE_DIR", str(directory))
    return directory


def _write_state(directory: Path, **values: str) -> Path:
    path = directory / "zapret2.install-state"
    path.write_text("".join(f"{key}={value}\n" for key, value in values.items()),
                    encoding="utf-8")
    return path


def _write_cache(root: Path, data) -> Path:
    path = paths.cache_dir(root) / "zapret2-install.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(data if isinstance(data, str) else json.dumps(data),
                    encoding="utf-8")
    return path


# --- фазы -------------------------------------------------------------------

@pytest.mark.parametrize("phase,reason,expected", [
    ("pending", "no_helper", "zapret2: отложено — нужен AUR-хелпер"),
    ("pending", "deferred-repo-password", "установка пакета из репозитория"),
    ("adopted", "", "zapret2: принят"),
    ("migrated", "", "zapret1 переведён на zapret2"),
    ("installed", "", "пакет установлен"),
    ("foreign", "", "чужой, не управляется omavpn"),
])
def test_status_and_describe_for_each_phase(tmp_path, monkeypatch, sandbox,
                                            phase, reason, expected):
    directory = _state_dir(tmp_path, monkeypatch)
    _write_state(directory, phase=phase, reason=reason, package="zapret2-bin",
                 version="1:1.0.8-1")
    state = zapret2.status(sandbox)
    assert state["phase"] == phase
    assert state["reason"] == (reason if phase else "")
    text = zapret2.describe(state)
    assert expected in text, text
    if phase in ("adopted", "migrated"):
        assert "1.0.8" in text, "версия должна быть без epoch/pkgrel"


def test_failed_describe_reports_rollback_and_backup(tmp_path, monkeypatch, sandbox):
    directory = _state_dir(tmp_path, monkeypatch)
    _write_state(directory, phase="failed", reason="setup failed",
                 backup="/var/backups/omavpn/zapret1-20260101-000000",
                 rollback="failed")
    state = zapret2.status(sandbox)
    assert state["phase"] == "failed"
    text = zapret2.describe(state)
    assert "провал" in text
    assert "откат не удался" in text
    assert "/var/backups/omavpn/zapret1-" in text


def test_unknown_phase_is_empty_not_garbage(tmp_path, monkeypatch, sandbox):
    directory = _state_dir(tmp_path, monkeypatch)
    _write_state(directory, phase="teleported", reason="секретная причина")
    state = zapret2.status(sandbox)
    assert state["phase"] == ""
    assert state["reason"] == "", "причина неизвестной фазы не показывается"
    assert "не установлен" in zapret2.describe(state)


# --- отсутствие и порча файлов ----------------------------------------------

def test_missing_files_give_empty_state(tmp_path, monkeypatch, sandbox):
    directory = _state_dir(tmp_path, monkeypatch)
    state = zapret2.status(sandbox)
    assert state["phase"] == ""
    assert state["deferred"] is False and state["needs_user"] is False
    assert Path(state["state_path"]) == directory / "zapret2.install-state"
    assert Path(state["cache_path"]) == paths.cache_dir(sandbox) / "zapret2-install.json"


def test_broken_state_and_cache_do_not_raise(tmp_path, monkeypatch, sandbox):
    directory = _state_dir(tmp_path, monkeypatch)
    (directory / "zapret2.install-state").write_text(
        "мусор без знака равенства\n=\nphase\nnest=1\nphase=pending\n",
        encoding="utf-8")
    _write_cache(sandbox, "{это не json")
    state = zapret2.status(sandbox)
    assert state["phase"] == "pending"
    assert state["deferred"] is False

    _write_cache(sandbox, json.dumps(["не", "словарь"]))
    state = zapret2.status(sandbox)
    assert state["phase"] == "pending"


def test_state_path_that_is_a_directory_is_ignored(tmp_path, monkeypatch, sandbox):
    directory = _state_dir(tmp_path, monkeypatch)
    (directory / "zapret2.install-state").mkdir()
    state = zapret2.status(sandbox)
    assert state["phase"] == ""


def test_cache_flags_and_upstream(tmp_path, monkeypatch, sandbox):
    _state_dir(tmp_path, monkeypatch)
    _write_cache(sandbox, {"deferred": True, "needs_user": True,
                           "upstream_version": "v1.0.9",
                           "upstream_status": "outdated"})
    state = zapret2.status(sandbox)
    assert state["deferred"] is True and state["needs_user"] is True
    assert state["upstream_version"] == "v1.0.9"
    assert state["upstream_status"] == "outdated"
    assert "отложена" in zapret2.describe(state)


# --- пути -------------------------------------------------------------------

def test_sandbox_paths_are_under_root(sandbox):
    assert zapret2.state_path() == sandbox / "etc" / "omavpn" / "zapret2.install-state"
    assert zapret2.marker_path() == sandbox / "etc" / "omavpn" / "zapret2.managed"
    assert zapret2.cache_path() == sandbox / ".cache" / "omavpn" / "zapret2-install.json"


def test_state_dir_env_wins_over_root(tmp_path, monkeypatch):
    directory = tmp_path / "custom"
    monkeypatch.setenv("ZAPRET2_STATE_DIR", str(directory))
    assert zapret2.state_path() == directory / "zapret2.install-state"
    assert zapret2.marker_path() == directory / "zapret2.managed"


def test_root_argument_wins_over_environment(tmp_path, sandbox):
    other = tmp_path / "other-root"
    assert zapret2.state_path(other) == other / "etc" / "omavpn" / "zapret2.install-state"
    assert zapret2.cache_path(other) == other / ".cache" / "omavpn" / "zapret2-install.json"


# --- describe никогда не бросает --------------------------------------------

@pytest.mark.parametrize("value", [
    None,
    {},
    {"phase": None},
    {"phase": 5},
    {"phase": "migrated", "version": None},
    {"phase": "pending", "reason": 7},
    {"phase": "failed", "rollback": 3, "backup": None},
    {"phase": "foreign", "reason": object()},
])
def test_describe_never_raises(value):
    assert isinstance(zapret2.describe(value), str)


def test_describe_fallback_mentions_usual_state():
    assert zapret2.describe({}) == "zapret2: не установлен"
    assert zapret2.describe({"deferred": True}) == (
        "zapret2: не установлен, установка отложена")
