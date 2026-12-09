"""FIXES3: откат виджета, busy-замок обновлений, лимит строки RPC, архивы tgws.

Всё безопасно: синтетические каталоги и архивы, локальные сокеты socketpair,
никакой сети, systemd, оболочки и живых путей. Архивы только распаковываются:
установленный «бинарь» — текстовый файл, он не запускается.
"""

from __future__ import annotations

import fcntl
import json
import os
import socket
import tarfile
import threading
import zipfile
from pathlib import Path

import pytest

from test_runtime_gate import (  # хелперы и фикстура из соседнего модуля
    _FakeBundle,
    _install_runtime,
    _snapshot,
    _write_bundle,
    updater,  # noqa: F401  (фикстура)
)
from omavpn_core import updater as core_updater

PLUGIN_REL = Path(".config") / "omarchy" / "plugins" / "io.github.blazeeers.omavpn"


def _fail_replace(updater, monkeypatch, predicate):
    real = os.replace

    def wrapper(src, dst, *args, **kwargs):
        if predicate(str(src), str(dst)):
            raise OSError(28, "No space left on device (инъекция)")
        return real(src, dst, *args, **kwargs)

    monkeypatch.setattr(updater.os, "replace", wrapper)


def _leftovers(parent: Path) -> list[str]:
    return sorted(p.name for p in parent.iterdir()
                  if p.name.startswith(".bypass-status-"))


def test_widget_commit_failure_restores_old_plugin(updater, tmp_path, monkeypatch):
    """Обычный сбой rename staged→PLUGIN_DIR: старый плагин возвращён целиком."""
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0")
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    before = _snapshot(plugin)
    plugin_dir = str(plugin)

    _fail_replace(updater, monkeypatch,
                  lambda src, dst: ".bypass-status-stage-" in src and dst == plugin_dir)

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is False, result
    assert "прежний виджет возвращён" in result["error"], result["error"]
    assert _snapshot(plugin) == before, "старый плагин должен остаться байт-в-байт"
    assert _leftovers(plugin.parent) == [], _leftovers(plugin.parent)


def test_widget_commit_failure_without_old_plugin_leaves_nothing(updater, tmp_path, monkeypatch):
    """Плагина раньше не было: при сбое новый PLUGIN_DIR удалён, мусора нет."""
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0")
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    import shutil
    shutil.rmtree(plugin)
    assert not plugin.exists()
    plugin_dir = str(plugin)

    _fail_replace(updater, monkeypatch,
                  lambda src, dst: ".bypass-status-stage-" in src and dst == plugin_dir)

    result = updater.update_widget(_FakeBundle(bundle))

    assert result["ok"] is False, result
    assert not plugin.exists(), "новый каталог должен быть удалён"
    assert _leftovers(plugin.parent) == [], _leftovers(plugin.parent)


def test_widget_updater_replace_failure_rolls_back_plugin(updater, tmp_path, monkeypatch):
    """Плагин уже подменён, но omavpn-updater не заменился — плагин откатан.

    Сначала доказываем, что замена вообще доходит до failpoint: в бандле должен
    быть bin/omavpn-updater (иначе ветка замены пропускается и тест ничего не
    проверяет), а счётчик должен показать ровно один вызов.
    """
    bundle = _write_bundle(tmp_path / "bundle", "4.1.0")
    updater_source = bundle / "bin" / "omavpn-updater"
    updater_source.write_bytes(b"#!/usr/bin/env python3\n# updater 4.1.0\n")
    plugin = _install_runtime(tmp_path / "home", "4.0.0")
    before = _snapshot(plugin)
    target_updater = Path(updater.LOCAL_BIN) / "omavpn-updater"
    assert updater_source.is_file(), "в бандле нет bin/omavpn-updater — failpoint недостижим"
    assert not target_updater.exists(), "цель замены не должна существовать до прогона"

    hits: list[tuple[str, str]] = []

    def predicate(src: str, dst: str) -> bool:
        if ".omavpn-updater." in src:
            hits.append((src, dst))
            return True
        return False

    _fail_replace(updater, monkeypatch, predicate)

    result = updater.update_widget(_FakeBundle(bundle))

    assert len(hits) == 1, f"failpoint вызван {len(hits)} раз: {hits}"
    assert result["ok"] is False, result
    assert "прежний виджет возвращён" in result["error"], result["error"]
    assert _snapshot(plugin) == before, "плагин должен вернуться к прежней версии"
    assert not target_updater.exists(), "updater не должен появиться после отката"
    assert not list(Path(updater.LOCAL_BIN).glob(".omavpn-updater.*")), "временный файл убран"
    assert _leftovers(plugin.parent) == [], _leftovers(plugin.parent)


def _hold_update_lock(updater):
    updater_path = Path(updater.UPDATE_LOCK)
    updater_path.parent.mkdir(parents=True, exist_ok=True)
    handle = open(updater_path, "a+")
    fcntl.flock(handle.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
    return handle


def test_second_update_is_busy_exit_75_without_touching_network(updater, monkeypatch, capsys):
    """Второй изменяющий прогон: busy, код 75, бандл/сеть не трогаются."""
    handle = _hold_update_lock(updater)
    monkeypatch.setattr(updater, "RepoBundle", lambda: (_ for _ in ()).throw(
        AssertionError("при busy сеть/бандл трогать нельзя")))
    try:
        code = updater.main(["--update-json", "--only", "all"])
    finally:
        handle.close()
    payload = json.loads(capsys.readouterr().out.strip().splitlines()[-1])
    assert code == 75, payload
    assert payload["busy"] is True
    assert payload["detail"]["lock"] == updater.UPDATE_LOCK


def test_second_auto_is_busy_exit_75(updater, monkeypatch, capsys):
    """Явный `--auto-json --apply` при занятом замке: 75 и без второго захвата."""
    handle = _hold_update_lock(updater)
    monkeypatch.setattr(updater, "RepoBundle", lambda: (_ for _ in ()).throw(
        AssertionError("при busy сеть/бандл трогать нельзя")))
    try:
        code = updater.main(["--auto-json", "--apply"])
    finally:
        handle.close()
    payload = json.loads(capsys.readouterr().out.strip().splitlines()[-1])
    assert code == 75, payload
    assert payload["busy"] is True
    assert payload["components"] == {} and payload["widget"] == {}


def test_auto_check_never_applies(updater, monkeypatch, capsys):
    """Таймерный `--auto-json` без --apply — только проверка, без сети и установки."""
    monkeypatch.setattr(
        updater, "network_updates", lambda force=False: (123.0, {}, False)
    )
    monkeypatch.setattr(updater, "RepoBundle", lambda: (_ for _ in ()).throw(
        AssertionError("проверка не должна скачивать архив")))
    code = updater.main(["--auto-json"])
    payload = json.loads(capsys.readouterr().out.strip().splitlines()[-1])
    assert code == 0, payload
    assert payload["applied"] is False
    assert payload["available"] == []
    assert payload["updates"] == {}
    assert any("только вручную" in m for m in payload["messages"])


def test_oversized_rpc_line_is_rejected_and_connection_closed(updater, tmp_path, monkeypatch):
    """Безобидный unit: лимит снижен до 64 байт, реальный 1 МиБ не задействован.

    Уязвимость не воспроизводится: проверяется только ветка «строка длиннее
    MAX_REQUEST_BYTES» на искусственно уменьшенном пределе и локальном
    socketpair. Никаких сетевых/реальных сокетов не создаётся.
    """
    from omavpn_core import api as api_mod

    monkeypatch.setattr(api_mod.JsonRpcServer, "MAX_REQUEST_BYTES", 64)
    server = api_mod.JsonRpcServer(api=object(), socket_path=tmp_path / "rpc.sock")
    client, peer = socket.socketpair()
    worker = threading.Thread(target=server._client_loop, args=(peer,), daemon=True)
    worker.start()
    try:
        limit = api_mod.JsonRpcServer.MAX_REQUEST_BYTES
        assert limit == 64
        line = (b'{"id":1,"method":"x","params":"' + b"a" * (limit + 8) + b'"}\n')
        assert len(line) > limit
        client.sendall(line)
        client.settimeout(5)
        answer = b""
        while b"\n" not in answer:
            chunk = client.recv(65536)
            if not chunk:
                break
            answer += chunk
        payload = json.loads(answer.splitlines()[0])
        assert payload["error"]["code"] == api_mod.ERROR_CODES["invalid_request"], payload
        assert "запрос больше" in payload["error"]["message"]
        assert client.recv(16) == b"", "соединение должно быть закрыто"
        worker.join(timeout=5)
        assert not worker.is_alive()
    finally:
        client.close()

# tgws-тесты старого контракта (zip → share/bin) удалены в TESTS4: FIXES4
# переводит агентский tgws в manual-отказ, проверки — tests/test_fix4_regressions.py.
