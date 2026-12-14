"""Регрессии повторного аудита d5d0ed4 для демона: N01, U07, U08, D01, D09,
D10, D13, C09.

Сценарии из отчёта: обычный запуск без исполнителя не меняет намерение,
отказ паузы не создаёт транзакцию, preparation согласуется с принятым start,
каталог и ревизия читаются атомарно, вложенный false/0 различается,
результат отмены фиксируется, текст исключения маскируется.
"""

from __future__ import annotations

import json
import socket
import time
from pathlib import Path
from threading import Event, Thread
from typing import Any
from unittest.mock import patch

import pytest

from bypass_manager.daemon import context, handlers, protocol, transport
from bypass_manager.daemon.dispatcher import Dispatcher
from bypass_manager.daemon.errors import IpcError
from bypass_manager.daemon.journal import OP_ACCEPTED, JournalStore, fingerprint
from bypass_manager.daemon.jsonrpc import encode_message

HANDLERS = handlers.HANDLERS


def _wait_job(core: context.DaemonCore, job_id: str) -> dict[str, Any]:
    for _ in range(250):
        row = core.jobs.get(job_id)
        if row is not None and row["state"] in ("failed", "cancelled",
                                                "succeeded"):
            return row
        time.sleep(0.01)
    raise AssertionError("задание не завершилось")


class TestAuditD5d0ed4Daemon:
    def test_n01_normal_mode_preserves_intent(self, tmp_path: Path) -> None:
        # Обычный запуск (без исполнителя): prepare не меняет намерение
        # пользователя и не трогает ядро — явный отказ до первой записи.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="plain",
                                  simulate=False)
        try:
            core.state.set_desired("on")
            before = core.snapshot()["config_rev"]
            try:
                core.update_guard.prepare("tx")
            except IpcError as exc:
                assert exc.kind == "FEATURE_UNAVAILABLE"
            assert core.state.connection_intent()["desired"] == "on"
            assert core.snapshot()["config_rev"] == before \
                or core.update_guard.has_active()
        finally:
            core.close()

    def test_u07_pause_refused_no_transaction(self, tmp_path: Path) -> None:
        # Исполнитель отказал останавливать соединение: пауза не выполнена,
        # транзакция не создаётся, ответ не заявляет paused при running.
        class RefusedStop(context.SimulatedBackend):
            def stop(self) -> bool:
                return False

        backend = RefusedStop()
        backend.start()
        core = context.DaemonCore(data_dir=tmp_path, instance_id="pause",
                                  backend=backend)
        try:
            try:
                reply = core.update_guard.prepare("tx")
            except IpcError:
                assert not core.update_guard.has_active()
                return
            assert not (reply["paused"] and backend.actual() == "running")
        finally:
            core.close()

    def test_u08_overlap_prepare_and_start(self, tmp_path: Path) -> None:
        # start уже в исполнителе и задержан: prepare не заявляет paused при
        # соединении, которое осталось работающим внутри паузы.
        entered = Event()
        proceed = Event()

        class SlowStart(context.SimulatedBackend):
            def start(self) -> bool:
                entered.set()
                proceed.wait(1)
                return super().start()

        core = context.DaemonCore(data_dir=tmp_path, instance_id="guard",
                                  backend=SlowStart())
        try:
            ticket = HANDLERS["connection.start"](
                core, {"operation_id": "start", "expected_config_rev": 1})
            assert entered.wait(1)
            try:
                pause = HANDLERS["core.prepare_update"](
                    core, {"transaction_id": "ab"})
            except IpcError:
                assert not core.update_guard.has_active()
                return
            proceed.set()
            _wait_job(core, ticket["job_id"])
            assert not (pause["paused"] and core.backend.actual() == "running")
        finally:
            proceed.set()
            core.close()

    def test_d09_catalog_snapshot_atomic(self, tmp_path: Path) -> None:
        # Замена каталога между чтениями не должна давать узлы A с ревизией B:
        # каталог и ревизия выдаются парой из одной критической секции.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="nodes")
        try:
            core.state.replace_nodes([{"id": "A"}])
            read = core.state.nodes

            def interleaved():
                rows = read()
                core.state.replace_nodes([{"id": "B"}])
                return rows

            with patch.object(core.state, "nodes", interleaved):
                out = HANDLERS["connection.nodes"](core, {})
            if out["catalog_rev"] == core.state.catalog_rev:
                assert out["nodes"] == read()
        finally:
            core.close()

    def test_d10_nested_boolean_change_bumps_rev(self, tmp_path: Path) -> None:
        # Вложенный false → 0 — это изменение (разные типы), ревизия растёт,
        # хранится int, а не bool.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="types")
        try:
            core.state.patch_settings({"x": {"flag": False}})
            rev = core.state.config_rev
            core.state.patch_settings({"x": {"flag": 0}})
            assert core.state.config_rev == rev + 1
            assert type(core.state.settings()["x"]["flag"]) is int
        finally:
            core.close()

    def test_d13_cancel_is_journaled(self, tmp_path: Path) -> None:
        # Отмена завершённого задания фиксируется в журнале: operations.get
        # по ID отмены не возвращает unknown.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="cancel",
                                  simulate=True)
        try:
            job = HANDLERS["checks.run"](core, {"operation_id": "a"})
            _wait_job(core, job["job_id"])
            HANDLERS["jobs.cancel"](
                core, {"operation_id": "b", "job_id": job["job_id"]})
            assert core.operation_result("b")["status"] != "unknown"
        finally:
            core.close()

    def test_d01_legacy_orphan_operation_reconciled(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, D01: старая версия оставила принятой операцию без
        # задания (коллизия при создании задания). Новая версия выявляет её
        # при старте: помечает failed с явным результатом «требуется сверка»,
        # история сохраняется, действие вслепую не повторяется; повтор даёт
        # явный отказ, а не «queued, job_id=null».
        params = {"operation_id": "two"}
        store = JournalStore(tmp_path / "operations.db")
        store.record_operation("two", "connection.start",
                               fingerprint("connection.start", params),
                               OP_ACCEPTED)
        store.close()
        core = context.DaemonCore(data_dir=tmp_path, instance_id="d01")
        try:
            op = core.journal.find_operation("two")
            assert op["status"] == "failed"
            assert "требуется сверка" in op["result_json"]
            assert core.journal.find_job_by_operation("two") is None
            executed = []
            with pytest.raises(IpcError) as exc_info:
                core.run_mutate("connection.start", params,
                                lambda: executed.append(1) or {}, "checks")
            assert exc_info.value.kind == "OUTCOME_UNKNOWN"
            assert executed == []
            health = HANDLERS["core.health"](core, {})
            assert health["readiness"]["reconciliation"]["orphaned"] == ["two"]
        finally:
            core.close()

    def test_d01_legacy_terminal_mismatch_reported(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, D01: несовпадающие терминальные состояния двух
        # таблиц (операция completed, задание failed) репортятся для сверки;
        # строки не переписываются — история сохраняется.
        store = JournalStore(tmp_path / "operations.db")
        store.reserve_operation("op-x", "checks.run", "fp", "j1", "checks",
                                "queued")
        store.update_job("j1", state="failed", result={"error": "X"})
        store.complete_operation("op-x", "completed", {"ok": True})
        store.close()
        core = context.DaemonCore(data_dir=tmp_path, instance_id="d01m")
        try:
            op = core.journal.find_operation("op-x")
            assert op["status"] == "completed"  # строка не переписана
            health = HANDLERS["core.health"](core, {})
            assert health["readiness"]["reconciliation"]["mismatched"] \
                == ["op-x"]
        finally:
            core.close()

    def test_u07_allow_interrupt_false_refuses_running(
            self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U07: allow_interrupt=false — работающее соединение
        # не прерывается: prepare отклоняется, транзакция не создаётся.
        backend = context.SimulatedBackend()
        backend.start()
        core = context.DaemonCore(data_dir=tmp_path, instance_id="ai",
                                  backend=backend)
        try:
            core.state.set_desired("on")
            with pytest.raises(IpcError) as exc_info:
                core.update_guard.prepare("tx", allow_interrupt=False)
            assert exc_info.value.kind == "FEATURE_UNAVAILABLE"
            assert not core.update_guard.has_active()
        finally:
            core.close()

    def test_u07_allow_interrupt_false_ok_when_off(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, U07: allow_interrupt=false и соединение выключено —
        # prepare проходит (пауза — no-op).
        core = context.DaemonCore(data_dir=tmp_path, instance_id="ai2",
                                  backend=context.SimulatedBackend())
        try:
            res = core.update_guard.prepare("tx", allow_interrupt=False)
            assert res["paused"] is True
        finally:
            core.close()

    def test_d05_update_capability_hidden_without_executor(
            self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, D05: без исполнителя возможность update не
        # объявляется в hello — клиент видит предел заранее.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="plain2",
                                  simulate=False)
        try:
            res = core.negotiate({"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands"})
            assert "update" not in set(res["capabilities"])
        finally:
            core.close()

    def test_d11_wrong_type_config_rejected(self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, D11: присутствующий ключ с неверным типом
        # (config_rev=null, settings=null, connection=[], nodes={},
        # catalog_rev=null) отклоняется, а не подменяется умолчанием.
        cases = [
            ("config.json", {"config_rev": None}),
            ("config.json", {"settings": None}),
            ("config.json", {"connection": []}),
            ("catalog.json", {"nodes": {}}),
            ("catalog.json", {"catalog_rev": None}),
        ]
        for index, (name, payload) in enumerate(cases):
            d = tmp_path / f"cfg{index}"
            d.mkdir()
            (d / name).write_text(json.dumps(payload), encoding="utf-8")
            with pytest.raises(IpcError) as exc_info:
                context.DaemonState(d)
            assert exc_info.value.kind == "DATA_INCOMPATIBLE"

    def test_d14_known_rejection_replayed_with_details(
            self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, D14: повтор известный отказ воспроизводит со своими
        # деталями (kind/retryable), а не обобщает до OUTCOME_UNKNOWN.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="replay")
        try:
            def failing():
                raise IpcError("STALE_REVISION", "ревизия устарела",
                               retryable=True)

            params = {"operation_id": "op-r", "expected_config_rev": 1}
            ticket = core.run_mutate("connection.start", params, failing,
                                     "connection.start")
            _wait_job(core, ticket["job_id"])
            with pytest.raises(IpcError) as exc_info:
                core.run_mutate("connection.start", params, failing,
                                "connection.start")
            assert exc_info.value.kind == "STALE_REVISION"
            assert exc_info.value.retryable is True
        finally:
            core.close()

    def test_c09_error_text_is_filtered(self, tmp_path: Path) -> None:
        # Исключение исполнителя с токеном не попадает в результат операции
        # сырым текстом — значение маскируется.
        class ErrorBackend(context.SimulatedBackend):
            def start(self) -> bool:
                raise OSError("token=FAKE_AUDIT_VALUE")

        core = context.DaemonCore(data_dir=tmp_path, instance_id="error",
                                  backend=ErrorBackend())
        try:
            ticket = HANDLERS["connection.start"](
                core, {"operation_id": "a", "expected_config_rev": 1})
            assert _wait_job(core, ticket["job_id"])["state"] == "failed"
            assert "FAKE_AUDIT_VALUE" not in json.dumps(
                core.operation_result("a"))
        finally:
            core.close()

    def test_d03_close_keeps_journal_until_worker_exits(
            self, tmp_path: Path, monkeypatch) -> None:
        # Аудит d5d0ed4, D03: длинное задание не должно получить
        # ProgrammingError на закрытой SQLite. join с коротким таймаутом
        # возвращает управление, поток ещё работает — close() держит журнал
        # открытым до выхода потока.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="d03",
                                  simulate=True)
        release = Event()
        started = Event()

        def fake_stop(timeout: float = 10.0) -> None:
            # Сентинел в очередь, но join короткий: поток ещё занят.
            core.jobs._queue.put((0, float("-inf"), "", None))
            core.jobs._worker.join(timeout=0.05)

        monkeypatch.setattr(core.jobs, "stop", fake_stop)
        try:
            def slow_job() -> dict[str, Any]:
                started.set()
                release.wait(5)
                return {}

            core.jobs.submit("op-d03", "test", slow_job)
            assert started.wait(2)
            closed = Event()

            def do_close() -> None:
                core.close()
                closed.set()

            thread = Thread(target=do_close)
            thread.start()
            time.sleep(0.2)
            # close() ждёт поток: журнал ещё открыт.
            assert core.journal.is_open()
            release.set()
            thread.join(timeout=10)
            assert closed.is_set()
            assert not core.jobs.worker_alive()
        finally:
            release.set()

    def test_c12_oversized_response_rejected(
            self, tmp_path: Path, monkeypatch) -> None:
        # Аудит d5d0ed4, C12: ответ больше лимита протокола не отправляется —
        # клиент отклонил бы непроверяемое сообщение; вместо него явный отказ.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="c12",
                                  simulate=True)
        try:
            dispatcher = Dispatcher(core)
            sock_a, sock_b = socket.socketpair()
            try:
                big = {"pad": "x" * (protocol.MAX_MESSAGE_BYTES + 16)}
                monkeypatch.setitem(HANDLERS, "connection.nodes",
                                    lambda c, p: big)
                raw = encode_message({"jsonrpc": "2.0", "id": 1,
                                      "method": "connection.nodes",
                                      "params": {}})
                dispatcher._handle_request(sock_a, raw)
                sock_b.settimeout(2.0)
                resp = json.loads(sock_b.recv(65536).decode().split("\n")[0])
                assert resp["error"]["data"]["kind"] == "RESPONSE_TOO_LARGE"
            finally:
                sock_b.close()
                sock_a.close()
        finally:
            core.close()

    def test_c01_server_drops_client_without_events(
            self, tmp_path: Path) -> None:
        # Аудит d5d0ed4, C01: после закрытия клиента сервер освобождает
        # подписчика даже без новых публикаций — зонд живости на тайм-ауте
        # чтения событийного канала, а не ожидание следующей отправки.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="c01")
        try:
            disp = Dispatcher(core)
            sock_a, sock_b = socket.socketpair()
            conn = transport.SocketConnection(sock_a)
            thread = Thread(target=lambda: disp.serve(conn), daemon=True)
            thread.start()
            sock_b.sendall(encode_message(
                {"jsonrpc": "2.0", "id": "h", "method": "core.hello",
                 "params": {"client": "t", "client_version": "1",
                            "api_versions": [1], "required": [],
                            "channel": "events"}}))
            sock_b.sendall(encode_message(
                {"jsonrpc": "2.0", "id": "s", "method": "events.subscribe",
                 "params": {"instance_id": "c01", "after_seq": 0}}))
            deadline = time.time() + 3.0
            while core.bus.subscriber_count == 0 and time.time() < deadline:
                time.sleep(0.02)
            assert core.bus.subscriber_count == 1
            sock_b.close()  # клиент ушёл; событий не публикуем
            deadline = time.time() + 3.0
            while core.bus.subscriber_count != 0 and time.time() < deadline:
                time.sleep(0.05)
            assert core.bus.subscriber_count == 0
            sock_a.close()
        finally:
            core.close()
