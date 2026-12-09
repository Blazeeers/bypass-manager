"""Регрессы fix2: equal-version preflight, partial all без shell restart, lock настроек.

Все тесты безопасны: синтетические каталоги, стабы внешних команд, никакой
сети, systemd, оболочки и живого ``$HOME``. Межпроцессный тест ограничен
таймаутом — зависание (дедлок) валит тест, а не прогон.
"""

from __future__ import annotations

import subprocess
import sys
import textwrap
import time
import types
from pathlib import Path

import pytest

from test_runtime_gate import (  # хелперы и фикстура из соседнего модуля тестов
    _FakeBundle,
    _install_runtime,
    _snapshot,
    _write_bundle,
    updater,  # noqa: F401  (фикстура импортируется по имени)
)


def _fake_auto(monkeypatch, updater, comp, wid):
    monkeypatch.setattr(
        updater, "cmd_update",
        lambda only, **kwargs: comp if only == "components" else wid,
    )
    calls: list[list[str]] = []

    def fake_run(cmd, **kwargs):
        calls.append(list(cmd))
        return fake_run.codes.pop(0) if fake_run.codes else (0, "")

    fake_run.codes = []
    monkeypatch.setattr(updater, "run", fake_run)
    monkeypatch.setattr(
        updater, "shutil",
        types.SimpleNamespace(which=lambda name: f"/stub/{name}"),
    )
    return calls


def test_partial_all_does_not_restart_shell(updater, monkeypatch):
    """Отказ компонентов + виджет просит restart: оболочку НЕ перезапускаем.

    До fix2 cmd_auto перезапускал shell до расчёта ok и на частичном отказе
    всё равно дёргал оболочку. Теперь restart_required=false и есть объяснение.
    """
    calls = _fake_auto(
        monkeypatch, updater,
        comp={"ok": False, "messages": ["components failed"], "error": "boom"},
        wid={"ok": True, "updated": True, "restart_required": True,
             "messages": ["widget ok"]},
    )

    result = updater.cmd_auto()

    assert result["ok"] is False, result
    assert result["restart_required"] is False
    assert calls == [], "оболочка перезапускаться не должна"
    assert any("не перезапущена" in m for m in result["messages"]), result["messages"]


def test_successful_auto_restarts_shell_once(updater, monkeypatch):
    """Полный успех: перезапуск ровно одной командой, без дублей."""
    calls = _fake_auto(
        monkeypatch, updater,
        comp={"ok": True, "updated": False, "messages": []},
        wid={"ok": True, "updated": True, "restart_required": True, "messages": []},
    )

    result = updater.cmd_auto()

    assert result["ok"] is True, result
    assert result["restart_required"] is True
    assert calls == [["/stub/omarchy-restart-shell"]], calls
    assert any("оболочка перезапущена" in m for m in result["messages"])


def test_restart_falls_back_when_first_command_fails(updater, monkeypatch):
    """Первая команда вернула код 1 — пробуем вторую, успех засчитываем."""
    calls = _fake_auto(
        monkeypatch, updater,
        comp={"ok": True, "updated": False, "messages": []},
        wid={"ok": True, "updated": True, "restart_required": True, "messages": []},
    )
    # Подменяем поведение: первая команда — отказ, вторая — успех.
    codes = [(1, ""), (0, "")]
    monkeypatch.setattr(
        updater, "run",
        lambda cmd, **kw: (calls.append(list(cmd)) or codes.pop(0)),
    )

    result = updater.cmd_auto()

    assert result["restart_required"] is True
    assert calls == [["/stub/omarchy-restart-shell"], ["omarchy", "restart", "shell"]], calls
    assert any("оболочка перезапущена" in m for m in result["messages"])


def test_settings_lock_serializes_processes_within_deadline(tmp_path):
    """Межпроцессный lock настроек: второй процесс ждёт первого, не зависает.

    Это проверка примитива ``store.file_lock`` / ``config.settings_lock`` на
    реальных процессах: два независимых интерпретатора, один держит lock,
    второй входит только после выхода. Жёсткий deadline (10 с на процесс)
    превращает возможный дедлок в падение теста, а не в зависший прогон.
    """
    repo_lib = str(Path(__file__).resolve().parents[1] / "lib")
    settings = tmp_path / "config" / "settings.json"
    order = tmp_path / "order.log"
    worker = tmp_path / "worker.py"
    worker.write_text(textwrap.dedent("""
        import sys, time
        sys.path.insert(0, sys.argv[1])
        from omavpn_core import store
        path, order, tag, hold = sys.argv[2], sys.argv[3], sys.argv[4], float(sys.argv[5])
        with store.file_lock(path):
            with open(order, "a", encoding="utf-8") as fh:
                fh.write(f"{tag} enter {time.time():.3f}\\n")
            time.sleep(hold)
            with open(order, "a", encoding="utf-8") as fh:
                fh.write(f"{tag} leave {time.time():.3f}\\n")
    """), encoding="utf-8")

    def args(tag: str, hold: str) -> list[str]:
        return [sys.executable, str(worker), repo_lib, str(settings), str(order), tag, hold]

    holder = subprocess.Popen(args("A", "0.6"), stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    try:
        # Даём первому процессу взять lock, затем второй пытается войти.
        time.sleep(0.2)
        waiter = subprocess.run(args("B", "0"), timeout=10, capture_output=True, text=True)
        assert waiter.returncode == 0, waiter.stderr
        holder.wait(timeout=10)
    finally:
        if holder.poll() is None:
            holder.kill()
            holder.wait(timeout=5)

    assert holder.returncode == 0
    lines = [line.split() for line in order.read_text(encoding="utf-8").splitlines()]
    assert [line[0] for line in lines] == ["A", "A", "B", "B"], lines
    b_enter = float(lines[2][2])
    a_leave = float(lines[1][2])
    # Абсолютное время (time.time), иначе сравнивать метки разных процессов нельзя.
    assert b_enter >= a_leave - 0.01, (
        f"второй процесс вошёл до выхода первого: {lines}")
