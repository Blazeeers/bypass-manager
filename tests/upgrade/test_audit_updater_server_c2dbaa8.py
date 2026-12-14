"""Регрессии аудита c2dbaa8 для сервера обновлятора: U10, U11.

Проверяются кадрирование (фрагментация, соседние строки) и согласование
версии/обязательных полей на сокетных парах и напрямую.
"""

from __future__ import annotations

import json
import socket
from pathlib import Path

import pytest
from bypass_manager_updater import (
    NullCoordinator,
    SimulatedReleaseSource,
    UpdateError,
    Updater,
)
from bypass_manager_updater.server import UpdaterServer, _encode


def make_release(releases_dir: Path, release_id: str, version: str,
                 payload: dict[str, str]) -> None:
    d = releases_dir / release_id
    d.mkdir(parents=True, exist_ok=True)
    (d / "meta.json").write_text(json.dumps(
        {"release_id": release_id, "version": version, "channel": "stable",
         "payload": payload}), encoding="utf-8")


@pytest.fixture
def server(tmp_path: Path):
    releases_dir = tmp_path / "releases"
    releases_dir.mkdir()
    make_release(releases_dir, "rel-2", "0.2.0", {"app.txt": "v2"})
    updater = Updater(
        data_dir=tmp_path / "updater",
        release_source=SimulatedReleaseSource(releases_dir),
        coordinator=NullCoordinator(), active_version="0.1.0")
    return UpdaterServer(updater, tmp_path / "data")


class TestAuditC2dbaa8UpdaterServer:
    def test_u10_fragmented_request_not_close(self) -> None:
        # Фрагменты одного JSON до и после двоеточия — не закрытие.
        from bypass_manager_updater.server import _Conn
        sock_a, sock_b = socket.socketpair()
        try:
            conn = _Conn(sock_a)
            sock_b.sendall(b'{"id":1,')       # фрагмент без LF
            sock_b.sendall(b'"method":"x"}\n')  # конец строки
            line = conn.recv_line()
            assert line is not None
            assert json.loads(line)["id"] == 1
        finally:
            sock_a.close()
            sock_b.close()

    def test_u10_two_lines_one_read(self) -> None:
        # Две строки в одном чтении — обе доставляются.
        from bypass_manager_updater.server import _Conn
        sock_a, sock_b = socket.socketpair()
        try:
            conn = _Conn(sock_a)
            sock_b.sendall(b'{"id":1}\n{"id":2}\n')
            first = json.loads(conn.recv_line())
            second = json.loads(conn.recv_line())
            assert first["id"] == 1
            assert second["id"] == 2
        finally:
            sock_a.close()
            sock_b.close()

    def test_u11_hello_incompatible_version(self, server, tmp_path) -> None:
        # Клиент без общей версии API получает отказ, а не успех.
        sock_a, sock_b = socket.socketpair()
        try:
            sock_b.sendall(_encode(
                {"jsonrpc": "2.0", "id": 1, "method": "updater.hello",
                 "params": {"client": "t", "client_version": "1",
                            "api_versions": [99]}}))
            server._handle(sock_a)  # завершится после отказа
            sock_a.close()
            raw = b""
            sock_b.settimeout(1.0)
            try:
                while True:
                    chunk = sock_b.recv(65536)
                    if not chunk:
                        break
                    raw += chunk
            except OSError:
                pass
            resp = json.loads(raw.decode().split("\n")[0])
            assert resp["error"]["data"]["kind"] == "API_INCOMPATIBLE"
        finally:
            sock_a.close()
            sock_b.close()

    def test_u11_incomplete_hello_rejected(self, server) -> None:
        # Аудит 80dec1f, U11: hello без client/client_version отвергается
        # (полнота контракта рукопожатия), а не принимается по одному
        # api_versions — раньше такой hello проходил согласование.
        sock_a, sock_b = socket.socketpair()
        try:
            sock_b.sendall(_encode(
                {"jsonrpc": "2.0", "id": 1, "method": "updater.hello",
                 "params": {"api_versions": [1]}}))
            server._handle(sock_a)  # завершится после отказа
            sock_a.close()
            raw = b""
            sock_b.settimeout(1.0)
            try:
                while True:
                    chunk = sock_b.recv(65536)
                    if not chunk:
                        break
                    raw += chunk
            except OSError:
                pass
            resp = json.loads(raw.decode().split("\n")[0])
            assert resp["error"]["data"]["kind"] == "INVALID_PARAMS"
        finally:
            sock_a.close()
            sock_b.close()

    def test_u11_unknown_method_code(self, server) -> None:
        # Неизвестный метод — kind METHOD_NOT_FOUND (код -32601 в диспетчере).
        with pytest.raises(UpdateError) as exc_info:
            server._call("updater.nonexistent", {})
        assert exc_info.value.kind == "METHOD_NOT_FOUND"

    def test_u11_install_missing_field_not_keyerror(self, server) -> None:
        # Отсутствие обязательного поля — INVALID_PARAMS, а не KeyError.
        with pytest.raises(UpdateError) as exc_info:
            server._call("updater.install", {"release_id": "rel-2"})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_u11_policy_set_requires_object(self, server) -> None:
        # policy.set без объекта политики — INVALID_PARAMS, не пустая правка.
        with pytest.raises(UpdateError) as exc_info:
            server._call("updater.policy.set", {})
        assert exc_info.value.kind == "INVALID_PARAMS"
