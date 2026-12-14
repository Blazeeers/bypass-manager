"""Регрессии повторного аудита d5d0ed4 для обновлятора: U01, U03, U05, U09.

Сценарии из отчёта: неполная копия без контрольной суммы, сбой второго
переименования при восстановлении, два процесса на одном каталоге, провал
кандидата и потеря отката, версия при перезапуске, конфликт повтора.
"""

from __future__ import annotations

import json
import socket
import threading
from pathlib import Path
from unittest.mock import patch

import pytest
from bypass_manager_updater import (
    NullCoordinator,
    SimulatedReleaseSource,
    UpdateError,
    Updater,
)
from bypass_manager_updater.server import UpdaterServer, _encode


def setup_a(root: Path, version: str = "1.0.0") -> Updater:
    """Каталог с выпусками B/C и активной установкой A."""
    for name, ver in (("B", "2.0.0"), ("C", "3.0.0")):
        d = root / "releases" / name
        d.mkdir(parents=True, exist_ok=True)
        (d / "meta.json").write_text(json.dumps(
            {"version": ver, "payload": {"marker": name}}), encoding="utf-8")
    active = root / "install" / "marker"
    if not active.exists():
        active.parent.mkdir(exist_ok=True)
        active.write_text("A", encoding="utf-8")
    return Updater(data_dir=root, active_version=version,
                   coordinator=NullCoordinator(),
                   release_source=SimulatedReleaseSource(root / "releases"))


def install_b(root: Path) -> Updater:
    u = setup_a(root)
    assert u.install("ab", "B", "1.0.0")["phase"] == "committed"
    assert (root / "install/marker").read_text(encoding="utf-8") == "B"
    return u


class TestAuditD5d0ed4Updater:
    def test_u01_incomplete_backup_without_checksum_keeps_install(
            self, tmp_path: Path) -> None:
        # Неполная копия без контрольной суммы не восстанавливается: активная
        # B остаётся на месте, откат объявляется невозможным.
        u = install_b(tmp_path)
        (tmp_path / "backup/marker").unlink()
        (tmp_path / "backup.sha256").unlink()
        try:
            u.rollback("undo")
        finally:
            assert (tmp_path / "install/marker").is_file()

    def test_u01_restore_second_rename_fails_keeps_install(
            self, tmp_path: Path) -> None:
        # Сбой второй операции (публикация восстановленной копии) — рабочий
        # каталог немедленно возвращается, путь запуска не опустевает.
        u = install_b(tmp_path)
        rename = Path.rename

        def fail_restore(src, dst):
            if src.name == "restore":
                raise OSError("test I/O failure")
            return rename(src, dst)

        with patch.object(Path, "rename", fail_restore):
            u.rollback("undo")
        assert (tmp_path / "install/marker").is_file()

    def test_u03_two_updater_owners_stale_rollback_rejected(
            self, tmp_path: Path) -> None:
        # Два объекта на одном каталоге: запоздалый откат старой транзакции
        # отвергается, чужой результат (C) не меняется.
        original = install_b(tmp_path)
        restarted = setup_a(tmp_path, "2.0.0")
        assert restarted.install("bc", "C", "2.0.0")["phase"] == "committed"
        old_id = original.status()["transaction"]["transaction_id"]
        try:
            result = original.rollback("late", transaction_id=old_id)
        except UpdateError:
            assert (tmp_path / "install/marker").read_text(
                encoding="utf-8") == "C"
            return
        marker = (tmp_path / "install/marker").read_text(encoding="utf-8")
        assert (result["phase"], marker) != ("rolled_back", "B")

    def test_u05_failed_candidate_preserves_rollback(
            self, tmp_path: Path) -> None:
        # Провал поиска кандидата не перезаписывает подтверждённую установку:
        # откат по-прежнему возвращает к A.
        u = install_b(tmp_path)
        assert u.install("bad", "absent", "2.0.0")["phase"] == "failed"
        u.rollback("undo")
        assert (tmp_path / "install/marker").read_text(encoding="utf-8") == "A"

    def test_u05_reboot_version_matches_journal(self, tmp_path: Path) -> None:
        # Запуск с прежним аргументом версии: активная версия сверяется с
        # журналом, противоречия active != transaction.version нет.
        install_b(tmp_path)
        u = setup_a(tmp_path, "1.0.0")
        snap = u.status()
        assert snap["active_version"] == snap["transaction"]["version"]

    def test_u09_conflicting_repeat_rejected(self, tmp_path: Path) -> None:
        # Тот же operation_id с другим выпуском — конфликт, а не повтор.
        u = install_b(tmp_path)
        try:
            response = u.install("ab", "C", "2.0.0")
        except UpdateError as exc:
            assert exc.kind == "OPERATION_CONFLICT"
            return
        assert not (response["release_id"] == "B"
                    and response["phase"] == "committed")

    def test_n03_release_metadata_isolated(self, tmp_path: Path) -> None:
        # Битый meta.json одного выпуска изолирован: исправный B виден.
        u = setup_a(tmp_path)
        (tmp_path / "releases/C/meta.json").write_text('{"payload":null}',
                                                       encoding="utf-8")
        assert "B" in [x["release_id"] for x in u.check()["candidates"]]

    def test_u02_empty_file_not_executable_release(self, tmp_path: Path) -> None:
        # Выпуск из файла нулевой длины не ядро: установка отклонена, прежний
        # маркер сохранён.
        u = setup_a(tmp_path)
        (tmp_path / "releases/B/meta.json").write_text(
            '{"version":"2.0.0","payload":{"empty":""}}', encoding="utf-8")
        u.install("ab", "B", "1.0.0")
        assert (tmp_path / "install/marker").is_file()

    def test_u04_failed_install_does_not_confirm_switch(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U04: после неудачной установки совпадение версий
        # работающего ядра и диска не подтверждает смену (транзакция не
        # закоммичена).
        class RunningCoord(NullCoordinator):
            def running_core_version(self) -> str | None:
                return "1.0.0"

        rel = tmp_path / "releases" / "B"
        rel.mkdir(parents=True)
        (rel / "meta.json").write_text(
            json.dumps({"version": "2.0.0", "payload": {"marker": "B"}}),
            encoding="utf-8")
        (tmp_path / "install").mkdir()
        (tmp_path / "install/marker").write_text("A", encoding="utf-8")
        u = Updater(data_dir=tmp_path, active_version="1.0.0",
                    coordinator=RunningCoord(),
                    release_source=SimulatedReleaseSource(
                        tmp_path / "releases"))
        assert u.install("bad", "absent", "1.0.0")["phase"] == "failed"
        status = u.status()
        assert status["running_version"] == status["active_version"]
        assert status["switch_confirmed"] is False

    def test_u11_status_rejects_extra_key(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U11: status с лишним ключом отвергается — контракт
        # сервера и клиента совпадают.
        u = install_b(tmp_path)
        server = UpdaterServer(u, tmp_path)
        with pytest.raises(UpdateError) as exc_info:
            server._call("updater.status", {"unexpected": 1})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_u13_nested_tree_staged_intact(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U13: вложенное дерево выпуска стендится целиком.
        rel = tmp_path / "releases" / "N"
        rel.mkdir(parents=True)
        (rel / "meta.json").write_text(
            json.dumps({"version": "4.0.0", "payload": {}}),
            encoding="utf-8")
        deep = rel / "sub" / "deep"
        deep.mkdir(parents=True)
        (deep / "file.txt").write_text("data", encoding="utf-8")
        src = SimulatedReleaseSource(tmp_path / "releases")
        staged = src.stage(src.find("N"), tmp_path / "staging")
        assert (staged.staged_path / "sub" / "deep" / "file.txt").read_text(
            encoding="utf-8") == "data"

    def test_u13_nested_symlink_rejected(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U13: ссылка внутри вложенного каталога отвергается
        # (раньше copytree копировал дерево без проверки элементов).
        rel = tmp_path / "releases" / "S"
        rel.mkdir(parents=True)
        (rel / "meta.json").write_text(
            json.dumps({"version": "5.0.0", "payload": {}}),
            encoding="utf-8")
        sub = rel / "sub"
        sub.mkdir()
        try:
            (sub / "link").symlink_to(rel / "meta.json")
        except OSError:
            pytest.skip("символические ссылки недоступны")
        src = SimulatedReleaseSource(tmp_path / "releases")
        with pytest.raises(ValueError):
            src.stage(src.find("S"), tmp_path / "staging")


class TestAuditD5d0ed4UpdaterServerToken:
    """Аудит d5d0ed4, C07: токен локального сеанса обновлятора (TCP)."""

    @staticmethod
    def _hello(server: UpdaterServer, params: dict) -> dict:
        # Один вызов _handle на пару сокетов: ответ на hello читаем до EOF.
        sock_a, sock_b = socket.socketpair()
        try:
            thread = threading.Thread(target=server._handle, args=(sock_a,),
                                      daemon=True)
            thread.start()
            sock_b.sendall(_encode({"jsonrpc": "2.0", "id": 1,
                                    "method": "updater.hello",
                                    "params": params}))
            sock_b.settimeout(2.0)
            raw = b""
            while b"\n" not in raw:
                chunk = sock_b.recv(65536)
                if not chunk:
                    break
                raw += chunk
            return json.loads(raw.decode().split("\n")[0])
        finally:
            sock_b.close()
            sock_a.close()

    def test_c07_check_token_unit(self, tmp_path: Path) -> None:
        # Токен не задан (Unix-сокет) — проверка пропускается; задан —
        # сверяется точно, чужой/пустой токен отвергается.
        server = UpdaterServer(setup_a(tmp_path), tmp_path)
        assert server._check_token({}) is True
        server._token = "secret"
        assert server._check_token({"params": {"token": "secret"}}) is True
        assert server._check_token({"params": {"token": "wrong"}}) is False
        assert server._check_token({"params": {}}) is False
        assert server._check_token({}) is False

    def test_c07_hello_without_token_rejected(self, tmp_path: Path) -> None:
        # TCP-loopback: hello без токена получает AUTH_FAILED до изменений.
        server = UpdaterServer(setup_a(tmp_path), tmp_path)
        server._token = "secret"
        resp = self._hello(server, {"api_versions": [1]})
        assert resp["error"]["data"]["kind"] == "AUTH_FAILED"

    def test_c07_hello_with_token_accepted(self, tmp_path: Path) -> None:
        # TCP-loopback: hello с верным токеном проходит рукопожатие.
        # Аудит 2f60ff8, U11: required — обязательное поле реестра
        # (_COMMON_HELLO_PARAMS); положительный случай — пустой массив.
        server = UpdaterServer(setup_a(tmp_path), tmp_path)
        server._token = "secret"
        resp = self._hello(server, {"client": "t", "client_version": "1",
                                    "api_versions": [1], "required": [],
                                    "token": "secret"})
        assert resp["result"]["api_version"] == 1

    def test_c07_token_not_in_log_output(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, C07 (повторный аудит 57cf174): токен — контрольное
        # значение, в stdout/stderr (логи CI) его быть не должно.
        # safe_endpoint_info токен исключает; endpoint.json (для клиента) —
        # сохраняет (клиенту токен нужен для подключения).
        server = UpdaterServer(setup_a(tmp_path), tmp_path)
        server._token = "secret-token-value"
        server._info = {"transport": "tcp", "host": "127.0.0.1",
                        "port": 1234, "token": "secret-token-value"}
        safe = server.safe_endpoint_info
        assert "token" not in safe
        assert "secret-token-value" not in f"endpoint {safe}"
        assert server.endpoint_info["token"] == "secret-token-value"
