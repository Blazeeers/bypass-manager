"""Интеграционный тест межпроцессного пути через реальный транспорт.

Аудит c2dbaa8, Q07: штатный прогон не исполнял ни строки транспорта демона
и клиентского пакета. Здесь демон (транспорт + диспетчер) и IPC-клиент
обмениваются через настоящий TCP-loopback сокет: hello (согласование +
токен), команда и состояние.
"""

from __future__ import annotations

from pathlib import Path

from bypass_manager_ipc import IpcClient

from bypass_manager.daemon import context, dispatcher
from bypass_manager.daemon.transport import (
    TcpLoopbackTransport,
    serve_forever,
    write_endpoint_file,
)


def test_daemon_transport_real_roundtrip(tmp_path: Path) -> None:
    core = context.DaemonCore(data_dir=tmp_path, instance_id="run-it",
                              simulate=True)
    transport = TcpLoopbackTransport(tmp_path)
    transport.start()
    write_endpoint_file(tmp_path, transport)
    disp = dispatcher.Dispatcher(
        core, auth_token=getattr(transport, "auth_token", None))
    stop = serve_forever(disp, transport)
    try:
        client = IpcClient(tmp_path, client_name="test-client")
        negotiated = client.connect()
        assert negotiated["api_version"] == 1
        assert negotiated["instance_id"] == "run-it"
        # Команда через реальный транспорт: состояние читается.
        state = client.call("state.get")
        assert "config_rev" in state
        assert state["instance_id"] == "run-it"
        # Мутация через транспорт: задание создаётся и завершается.
        res = client.call("settings.patch", {
            "operation_id": "op-it", "patch": {"theme": "dark"},
            "expected_config_rev": state["config_rev"]})
        assert res["status"] == "queued"
        client.close()
    finally:
        stop.set()
        transport.stop()
        core.close()


def test_daemon_transport_rejects_bad_token(tmp_path: Path) -> None:
    # Аудит c2dbaa8, C07/Q07: клиент без верного токена отклоняется
    # демоном через реальный транспорт.
    core = context.DaemonCore(data_dir=tmp_path, instance_id="run-bad",
                              simulate=True)
    transport = TcpLoopbackTransport(tmp_path)
    transport.start()
    write_endpoint_file(tmp_path, transport)
    disp = dispatcher.Dispatcher(
        core, auth_token=getattr(transport, "auth_token", None))
    stop = serve_forever(disp, transport)
    try:
        # Подменяем эндпоинт: токен не записываем (клиент пошлёт hello без
        # токена) — демон с заданным токеном должен отклонить.
        info = transport.endpoint_info
        info.pop("token", None)
        from bypass_manager_ipc.transport import ClientConnection
        conn = ClientConnection.connect(info)
        try:
            conn.send({"jsonrpc": "2.0", "id": 1, "method": "core.hello",
                       "params": {"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands"}})
            msg = conn.recv_message(timeout=2.0)
            assert msg is not None
            assert msg["error"]["data"]["kind"] == "PERMISSION_DENIED"
        finally:
            conn.close()
    finally:
        stop.set()
        transport.stop()
        core.close()
