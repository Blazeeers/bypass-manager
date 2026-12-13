"""Тесты диспетчера: рукопожатие, каналы, идемпотентность, ошибки (§3, §4)."""

from __future__ import annotations

import json
import threading
import time
from pathlib import Path
from typing import Any

import pytest

from bypass_manager.daemon import context, dispatcher, jsonrpc


class FakeConn:
    """Соединение с блокирующим recv и списком исходящих сообщений."""

    def __init__(self) -> None:
        self.inbox: list[bytes] = []
        self.outbox: list[bytes] = []
        self.closed = False
        self._cond = threading.Condition()

    def push(self, obj: dict[str, Any]) -> None:
        with self._cond:
            self.inbox.append(jsonrpc.encode_message(obj))
            self._cond.notify_all()

    def recv(self, n: int) -> bytes:
        with self._cond:
            while not self.inbox and not self.closed:
                self._cond.wait(0.25)
            if self.inbox:
                return self.inbox.pop(0)
            return b""

    def send(self, data: bytes) -> None:
        self.outbox.append(data)

    def close(self) -> None:
        with self._cond:
            self.closed = True
            self._cond.notify_all()

    def responses(self) -> list[dict[str, Any]]:
        return [json.loads(line) for line in self.outbox]


@pytest.fixture
def core(tmp_path: Path):
    core = context.DaemonCore(data_dir=tmp_path, instance_id="run-test")
    core.state.replace_nodes([{"id": "n1", "name": "Node 1"},
                              {"id": "n2", "name": "Node 2"}])
    yield core
    core.close()


@pytest.fixture
def session(core):
    """Диспетчер + соединение; возвращает (conn, helper-функции)."""
    disp = dispatcher.Dispatcher(core)
    conn = FakeConn()
    thread = threading.Thread(target=lambda: disp.serve(conn), daemon=True)
    thread.start()

    def call(method: str, params: dict[str, Any] | None = None,
             request_id: str = "r") -> dict[str, Any]:
        conn.push({"jsonrpc": "2.0", "id": request_id, "method": method,
                   "params": params or {}})
        deadline = time.time() + 3.0
        while time.time() < deadline:
            for resp in conn.responses():
                if resp.get("id") == request_id:
                    return resp
            time.sleep(0.02)
        raise TimeoutError(f"нет ответа на {method}")

    def hello(channel: str = "commands") -> dict[str, Any]:
        return call("core.hello", {
            "client": "test", "client_version": "1", "api_versions": [1],
            "required": [], "channel": channel}, request_id="hello")

    yield conn, call, hello
    conn.close()
    thread.join(timeout=2.0)


def wait_job(core, job_id: str, timeout: float = 3.0) -> dict[str, Any]:
    deadline = time.time() + timeout
    while time.time() < deadline:
        job = core.jobs.get(job_id)
        if job and job["state"] in ("succeeded", "failed", "cancelled"):
            return job
        time.sleep(0.02)
    raise TimeoutError(f"задание {job_id} не завершилось")


class TestHandshake:
    def test_hello_negotiates(self, session) -> None:
        conn, call, hello = session
        result = hello()["result"]
        assert result["api_version"] == 1
        assert result["instance_id"] == "run-test"
        assert "state.read" in result["capabilities"]

    def test_hello_required_capability_missing(self, core) -> None:
        disp = dispatcher.Dispatcher(core)
        conn = FakeConn()
        t = threading.Thread(target=lambda: disp.serve(conn), daemon=True)
        t.start()
        conn.push({"jsonrpc": "2.0", "id": "h", "method": "core.hello",
                   "params": {"client": "t", "client_version": "1",
                              "api_versions": [1],
                              "required": ["nonexistent.cap"],
                              "channel": "commands"}})
        time.sleep(0.3)
        resp = conn.responses()[0]
        assert resp["error"]["data"]["kind"] == "API_INCOMPATIBLE"
        conn.close()
        t.join(timeout=2.0)

    def test_first_message_must_be_hello(self, core) -> None:
        disp = dispatcher.Dispatcher(core)
        conn = FakeConn()
        t = threading.Thread(target=lambda: disp.serve(conn), daemon=True)
        t.start()
        conn.push({"jsonrpc": "2.0", "id": "1", "method": "state.get",
                   "params": {}})
        time.sleep(0.3)
        # Аудит c2dbaa8, C11: сбой рукопожатия получает структурированную
        # ошибку (раньше соединение разрывалось молча).
        responses = conn.responses()
        assert len(responses) == 1
        assert responses[0]["error"]["data"]["kind"] == "METHOD_NOT_FOUND"
        conn.close()
        t.join(timeout=2.0)


class TestCommandsChannel:
    def test_state_get(self, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("state.get", request_id="s")
        assert resp["result"]["instance_id"] == "run-test"
        assert resp["result"]["config_rev"] == 1

    def test_unknown_method(self, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("no.such", request_id="u")
        assert resp["error"]["code"] == -32601

    def test_invalid_params(self, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("jobs.get", {"job_id": 5}, request_id="p")
        assert resp["error"]["data"]["kind"] == "INVALID_PARAMS"

    def test_settings_patch_and_replay(self, core, session) -> None:
        conn, call, hello = session
        hello()
        params = {"operation_id": "op1", "patch": {"theme": "dark"},
                  "expected_config_rev": 1}
        first = call("settings.patch", params, request_id="a")
        assert first["result"]["status"] == "queued"
        job = wait_job(core, first["result"]["job_id"])
        assert job["state"] == "succeeded"
        # Повтор с тем же operation_id и параметрами — та же задача.
        again = call("settings.patch", params, request_id="b")
        assert again["result"]["job_id"] == first["result"]["job_id"]

    def test_stale_revision(self, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("settings.patch", {
            "operation_id": "op-stale", "patch": {"theme": "dark"},
            "expected_config_rev": 99}, request_id="st")
        assert resp["error"]["data"]["kind"] == "STALE_REVISION"

    def test_operation_conflict(self, core, session) -> None:
        conn, call, hello = session
        hello()
        call("settings.patch", {"operation_id": "op-c",
                                "patch": {"theme": "dark"},
                                "expected_config_rev": 1}, request_id="c1")
        # Тот же operation_id, другие параметры — конфликт.
        resp = call("settings.patch", {"operation_id": "op-c",
                                       "patch": {"theme": "light"},
                                       "expected_config_rev": 1},
                    request_id="c2")
        assert resp["error"]["data"]["kind"] == "OPERATION_CONFLICT"


class TestConnectionFlow:
    def test_select_node(self, core, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("connection.select", {
            "operation_id": "sel1", "expected_config_rev": 1,
            "catalog_rev": 2, "node_id": "n1", "mode": "manual"},
            request_id="sel")
        job = wait_job(core, resp["result"]["job_id"])
        assert job["state"] == "succeeded"
        assert job["result"]["selected"] == "n1"
        snap = call("state.get", request_id="snap")["result"]
        assert snap["connection"]["selected"] == "n1"

    def test_select_unknown_node(self, session) -> None:
        conn, call, hello = session
        hello()
        resp = call("connection.select", {
            "operation_id": "sel-x", "expected_config_rev": 1,
            "catalog_rev": 2, "node_id": "nope"}, request_id="sx")
        # Проверка узла синхронна: неизвестный узел — ошибка при приёме.
        assert resp["error"]["data"]["kind"] == "INVALID_REQUEST"


class TestUpdateTransaction:
    def test_prepare_then_commit(self, core, session) -> None:
        conn, call, hello = session
        hello()
        prep = call("core.prepare_update", {"transaction_id": "tx1"},
                    request_id="prep")
        assert prep["result"]["state"] == "prepared"
        # Вторая активная транзакция отклоняется.
        again = call("core.prepare_update", {"transaction_id": "tx2"},
                     request_id="prep2")
        assert again["error"]["data"]["kind"] == "UPDATE_IN_PROGRESS"
        commit = call("core.commit_update", {"transaction_id": "tx1"},
                      request_id="commit")
        assert commit["result"]["state"] == "committed"

    def test_abort_rollback(self, core, session) -> None:
        conn, call, hello = session
        hello()
        core.state.set_desired("on")
        call("core.prepare_update", {"transaction_id": "txa"},
             request_id="pa")
        # prepare ставит на паузу (desired=off); abort восстанавливает.
        abort = call("core.abort_update", {"transaction_id": "txa"},
                     request_id="ab")
        assert abort["result"]["state"] == "aborted"
        assert core.state.connection_intent()["desired"] == "on"
