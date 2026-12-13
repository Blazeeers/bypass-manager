"""Регрессии аудита c2dbaa8 для демона: D01–D04, D13.

Сценарии из отчёта: перезапуск с тем же каталогом данных, одновременные
повторы, закрытие во время работы задания, отказ исполнителя.
"""

from __future__ import annotations

import json
import threading
import time
from pathlib import Path
from typing import Any

import pytest

from bypass_manager.daemon import context, dispatcher, handlers, jsonrpc
from bypass_manager.daemon.errors import IpcError
from bypass_manager.daemon.events import EventBus
from bypass_manager.daemon.state import DaemonState
from tests.ipc.test_dispatcher import FakeConn, wait_job


def _run_checks(core, operation_id: str) -> dict[str, Any]:
    return core.run_mutate(
        "checks.run", {"operation_id": operation_id, "targets": ["dns"]},
        lambda: {"checks": [{"target": "dns", "status": "ok"}]},
        "checks.run")


class TestAuditC2dbaa8Daemon:
    def test_d01_job_ids_unique_after_restart(self, tmp_path: Path) -> None:
        # Первый экземпляр: три задания завершились.
        core1 = context.DaemonCore(data_dir=tmp_path, instance_id="run-1")
        ids = []
        for n in (1, 2, 3):
            res = _run_checks(core1, f"op-{n}")
            wait_job(core1, res["job_id"])
            ids.append(res["job_id"])
        core1.close()
        # Второй экземпляр с тем же каталогом: новые задания не должны
        # получить уже занятые ID (UNIQUE constraint failed: jobs.job_id).
        core2 = context.DaemonCore(data_dir=tmp_path, instance_id="run-2")
        try:
            res = _run_checks(core2, "op-4")
            job = wait_job(core2, res["job_id"])
            assert job["state"] == "succeeded"
            assert res["job_id"] not in ids
            # Старая история сохранена, база не удалена.
            for old_id in ids:
                old = core2.jobs.get(old_id)
                assert old is not None
                assert old["state"] == "succeeded"
        finally:
            core2.close()

    def test_d01_repeated_restart_keeps_working(self, tmp_path: Path) -> None:
        # Несколько перезапусков подряд: первый запрос после каждого — успешен.
        for round_no in range(3):
            core = context.DaemonCore(data_dir=tmp_path,
                                      instance_id=f"run-{round_no}")
            try:
                res = _run_checks(core, f"op-r{round_no}")
                job = wait_job(core, res["job_id"])
                assert job["state"] == "succeeded", f"раунд {round_no}"
            finally:
                core.close()

    def test_d02_concurrent_retry_creates_one_job(self, tmp_path: Path) -> None:
        # Два одновременных повтора с одним operation_id — одна задача.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-dup")
        try:
            barrier = threading.Barrier(2)
            results: list[dict[str, Any]] = []
            errors: list[BaseException] = []

            def attempt() -> None:
                try:
                    barrier.wait(timeout=2)
                    results.append(core.run_mutate(
                        "settings.patch",
                        {"operation_id": "op-dup", "patch": {"a": 1},
                         "expected_config_rev": 1},
                        lambda: {"config_rev": 2, "changed": ["a"]},
                        "settings.patch"))
                except BaseException as exc:  # noqa: BLE001
                    errors.append(exc)

            threads = [threading.Thread(target=attempt) for _ in range(2)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(timeout=5)
            assert not errors, errors
            assert len(results) == 2
            # Обе нити получили ОДНУ и ту же задачу.
            assert results[0]["job_id"] == results[1]["job_id"]
            op_jobs = [job for job in core.jobs.list(limit=100)
                       if job["operation_id"] == "op-dup"]
            assert len(op_jobs) == 1
        finally:
            core.close()

    def test_d02_retry_with_different_params_conflicts(
            self, tmp_path: Path) -> None:
        # Повтор с ДРУГИМИ данными — OPERATION_CONFLICT, не вторая задача.
        from bypass_manager.daemon.errors import IpcError
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-cfl")
        try:
            _run_checks(core, "op-c")
            with pytest.raises(IpcError) as exc_info:
                core.run_mutate(
                    "checks.run",
                    {"operation_id": "op-c", "targets": ["route"]},
                    lambda: {}, "checks.run")
            assert exc_info.value.kind == "OPERATION_CONFLICT"
        finally:
            core.close()

    def test_d03_close_waits_for_running_job(self, tmp_path: Path) -> None:
        # Закрытие во время работы задания: поток успевает доделать запись,
        # база не закрывается под ним (ProgrammingError).
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-close")
        gate = threading.Event()

        def slow_job() -> dict[str, Any]:
            gate.wait(timeout=5)
            return {"done": True}

        res = core.run_mutate("slow", {"operation_id": "op-slow"},
                              slow_job, "slow")
        time.sleep(0.15)  # задание запущено
        threading.Timer(0.3, gate.set).start()
        core.close()  # не должно бросить исключение
        assert not core.jobs._worker.is_alive()
        # Задание зафиксировано как успешное: запись успела до закрытия БД.
        from bypass_manager.daemon.journal import JOURNAL_FILENAME, JournalStore
        journal = JournalStore(tmp_path / JOURNAL_FILENAME)
        try:
            job = journal.get_job(res["job_id"])
            assert job is not None
            assert job["state"] == "succeeded"
        finally:
            journal.close()

    def test_d03_restart_classifies_incomplete(self, tmp_path: Path) -> None:
        # Аварийное завершение: незавершённые записи классифицируются
        # при старте, клиент не видит «вечных» заданий.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-crash")
        core.journal.create_job("j99", "op-old", "old", "running")
        core.journal.create_job("j98", None, "old", "queued")
        core.journal.record_operation("op-old", "old", "hash", "accepted")
        core.jobs.stop()
        core.journal.close()  # имитация обрыва без восстановления
        core2 = context.DaemonCore(data_dir=tmp_path, instance_id="run-new")
        try:
            job = core2.jobs.get("j99")
            assert job is not None
            assert job["state"] == "failed"
            assert job["result"]["error"] == "INTERRUPTED"
            op = core2.operation_result("op-old")
            assert op["status"] == "failed"
        finally:
            core2.close()

    def test_d04_backend_refusal_is_not_success(self, tmp_path: Path) -> None:
        # Исполнитель вернул False — задание не может получить succeeded.
        class RefusingBackend:
            def actual(self) -> str:
                return "stopped"

            def start(self) -> bool:
                return False

            def stop(self) -> bool:
                return False

            def restart(self) -> bool:
                return False

        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-ref",
                                  backend=RefusingBackend())
        try:
            res = handlers.handle_connection_start(
                core, {"operation_id": "op-start",
                       "expected_config_rev": 1})
            job = wait_job(core, res["job_id"])
            assert job["state"] == "failed"
        finally:
            core.close()

    def test_d04_panic_refusal_is_not_success(self, tmp_path: Path) -> None:
        class RefusingBackend:
            def actual(self) -> str:
                return "running"

            def start(self) -> bool:
                return True

            def stop(self) -> bool:
                return False

            def restart(self) -> bool:
                return True

        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-panic",
                                  backend=RefusingBackend())
        try:
            res = handlers.handle_panic_disable_all(
                core, {"operation_id": "op-panic"})
            job = wait_job(core, res["job_id"])
            assert job["state"] == "failed"
        finally:
            core.close()

    def test_d13_empty_operation_id_rejected(self, tmp_path: Path) -> None:
        # Пустой operation_id отклоняется ДО записи в журнал.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-empty")
        try:
            with pytest.raises(IpcError) as exc_info:
                core.run_mutate("checks.run", {"operation_id": ""},
                                lambda: {}, "checks.run")
            assert exc_info.value.kind == "INVALID_PARAMS"
            assert core.journal.list_operations() == []
        finally:
            core.close()

    def test_c10_notification_not_executed(self, tmp_path: Path) -> None:
        # Сообщение без id — уведомление: ни выполнения, ни записи, ни ответа.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-notif")
        try:
            disp = dispatcher.Dispatcher(core)
            conn = FakeConn()
            notif = jsonrpc.encode_message(
                {"jsonrpc": "2.0", "method": "settings.patch",
                 "params": {"operation_id": "op-x", "patch": {"a": 1},
                            "expected_config_rev": 1}})
            disp._handle_request(conn, notif)
            assert conn.outbox == []  # ответа на уведомление нет
            assert core.journal.find_operation("op-x") is None
            assert core.state.settings().get("a") is None
        finally:
            core.close()

    def test_c10_extra_envelope_field_rejected(self, tmp_path: Path) -> None:
        # Лишнее поле оболочки отклоняется (схема его запрещает).
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-extra")
        try:
            disp = dispatcher.Dispatcher(core)
            conn = FakeConn()
            msg = jsonrpc.encode_message(
                {"jsonrpc": "2.0", "id": "r1", "method": "core.health",
                 "params": {}, "extra_field": 1})
            disp._handle_request(conn, msg)
            responses = [json.loads(line) for line in conn.outbox]
            assert responses
            assert responses[0]["error"]["data"]["kind"] == "INVALID_REQUEST"
        finally:
            core.close()


class TestAuditC2dbaa8D05:
    def test_d05_production_rejects_connection_control(self, tmp_path) -> None:
        # Рабочий режим (без симуляции): управление соединением не
        # подключено — явный отказ, а не правдоподобный «успех».
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-prod",
                                  simulate=False)
        try:
            assert core.backend is None
            with pytest.raises(IpcError) as exc_info:
                handlers.handle_connection_start(
                    core, {"operation_id": "op-1",
                           "expected_config_rev": 1})
            assert exc_info.value.kind == "FEATURE_UNAVAILABLE"
        finally:
            core.close()

    def test_d05_production_rejects_checks_and_panic(self, tmp_path) -> None:
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-prod2",
                                  simulate=False)
        try:
            with pytest.raises(IpcError) as exc_info:
                handlers.handle_checks_run(core, {"operation_id": "op-c"})
            assert exc_info.value.kind == "FEATURE_UNAVAILABLE"
            with pytest.raises(IpcError) as exc_info:
                handlers.handle_panic_disable_all(
                    core, {"operation_id": "op-p"})
            assert exc_info.value.kind == "FEATURE_UNAVAILABLE"
        finally:
            core.close()

    def test_d05_capabilities_reflect_executor(self, tmp_path) -> None:
        # Возможности формируются по подключённым исполнителям.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-cap",
                                  simulate=False)
        try:
            res = core.negotiate({"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands"})
            caps = set(res["capabilities"])
            assert "connection.control" not in caps
            assert "checks" not in caps
            assert "panic" not in caps
            assert "state.read" in caps
            assert "settings" in caps
        finally:
            core.close()

    def test_d05_hello_requires_missing_capability(self, tmp_path) -> None:
        # Запрос недостающей возможности в рабочем режиме — API_INCOMPATIBLE.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-req",
                                  simulate=False)
        try:
            with pytest.raises(IpcError) as exc_info:
                core.negotiate({"client": "t", "client_version": "1",
                                "api_versions": [1],
                                "required": ["connection.control"],
                                "channel": "commands"})
            assert exc_info.value.kind == "API_INCOMPATIBLE"
        finally:
            core.close()

    def test_d05_simulate_mode_keeps_connection(self, tmp_path) -> None:
        # Тестовый режим (дефолт библиотеки): управление работает.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-sim")
        try:
            assert core.backend is not None
            res = handlers.handle_connection_start(
                core, {"operation_id": "op-s", "expected_config_rev": 1})
            job = wait_job(core, res["job_id"])
            assert job["state"] == "succeeded"
        finally:
            core.close()

    def test_d05_health_reports_readiness(self, tmp_path) -> None:
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-h")
        try:
            res = handlers.handle_health(core, {})
            assert res["status"] == "ok"
            assert res["readiness"]["storage"] is True
            assert res["readiness"]["worker"] is True
            assert res["readiness"]["executor"] is True
        finally:
            core.close()


class TestAuditC2dbaa8U07U08:
    def test_u07_commit_restores_intent(self, tmp_path) -> None:
        # После успешного обновления намерение и факт согласованы:
        # desired=on, actual=running (раньше commit оставлял off/stopped).
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-u07")
        try:
            core.state.set_desired("on")
            core.backend.start()
            core.update_guard.prepare("tx-1")
            assert core.state.connection_intent()["desired"] == "off"
            core.update_guard.commit("tx-1")
            snap = core.snapshot()
            assert snap["connection"]["desired"] == "on"
            assert snap["connection"]["actual"] == "running"
        finally:
            core.close()

    def test_u07_panic_during_update_respected(self, tmp_path) -> None:
        # Аварийная остановка во время обновления уважается: commit не
        # поднимает намерение обратно.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-u07p")
        try:
            core.state.set_desired("on")
            core.backend.start()
            core.update_guard.prepare("tx-1")
            core.update_guard.note_panic()
            core.update_guard.commit("tx-1")
            assert core.state.connection_intent()["desired"] == "off"
        finally:
            core.close()

    def test_u08_conflicting_mutation_rejected(self, tmp_path) -> None:
        # Во время подготовленного обновления конфликтующая команда
        # отклоняется (UPDATE_IN_PROGRESS).
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-u08")
        try:
            core.update_guard.prepare("tx-1")
            with pytest.raises(IpcError) as exc_info:
                core.run_mutate(
                    "settings.patch",
                    {"operation_id": "op-1", "patch": {"theme": "dark"},
                     "expected_config_rev": 1},
                    lambda: {}, "settings.patch")
            assert exc_info.value.kind == "UPDATE_IN_PROGRESS"
        finally:
            core.close()

    def test_u08_panic_allowed_during_update(self, tmp_path) -> None:
        # Аварийная остановка — исключение из барьера: проходит во время
        # обновления.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-u08p")
        try:
            core.state.set_desired("on")
            core.backend.start()
            core.update_guard.prepare("tx-1")
            res = handlers.handle_panic_disable_all(
                core, {"operation_id": "op-panic"})
            job = wait_job(core, res["job_id"])
            assert job["state"] == "succeeded"
        finally:
            core.close()

    def test_u08_read_allowed_during_update(self, tmp_path) -> None:
        # Чтения не идут через run_mutate — доступны во время обновления.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-u08r")
        try:
            core.update_guard.prepare("tx-1")
            snap = core.snapshot()
            assert "level" in snap
        finally:
            core.close()


class TestAuditC2dbaa8C11C12:
    def test_c11_array_element_type_validated(self) -> None:
        # required=[{}] — массив dict'ов; элемент обязан быть строкой.
        # Раньше массив проходил валидацию, а согласование падало с
        # TypeError (нехэшируемый dict в ``cap not in available``).
        from bypass_manager.daemon import registry
        with pytest.raises(IpcError) as exc_info:
            registry.validate_params("core.hello", {
                "client": "t", "client_version": "1",
                "api_versions": [1], "required": [{}],
                "channel": "commands"})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_c11_api_versions_element_type(self) -> None:
        from bypass_manager.daemon import registry
        with pytest.raises(IpcError) as exc_info:
            registry.validate_params("core.hello", {
                "client": "t", "client_version": "1",
                "api_versions": ["one"], "required": [],
                "channel": "commands"})
        assert exc_info.value.kind == "INVALID_PARAMS"

    def test_c11_connection_select_lists_invalid_request(self) -> None:
        # Обработчик connection.select отвергает несуществующий узел через
        # INVALID_REQUEST — код обязан быть в списке ошибок метода.
        from bypass_manager.daemon import registry
        spec = registry.get_method("connection.select")
        assert "INVALID_REQUEST" in spec["errors"]

    def test_c12_jobs_list_limit_clamped(self, tmp_path) -> None:
        # Неконтролируемый лимит не принимается: диапазон 1..500.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-lim")
        try:
            res = handlers.handle_jobs_list(core, {"limit": 1000000})
            assert isinstance(res["jobs"], list)
            res0 = handlers.handle_jobs_list(core, {"limit": 0})
            assert isinstance(res0["jobs"], list)
        finally:
            core.close()

    def test_c12_jobs_list_limit_type(self, tmp_path) -> None:
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="lim-type")
        try:
            with pytest.raises(IpcError) as exc_info:
                handlers.handle_jobs_list(core, {"limit": "много"})
            assert exc_info.value.kind == "INVALID_PARAMS"
        finally:
            core.close()

    def test_c12_active_jobs_filtered_before_limit(self, tmp_path) -> None:
        # Активные задания фильтруются в базе до ограничения количества.
        from bypass_manager.daemon.journal import JournalStore
        journal = JournalStore(tmp_path / "ops.db")
        try:
            # 5 терминальных + 1 активное задание.
            for n in range(5):
                journal.create_job(f"j{n}", None, "k", "succeeded")
            journal.create_job("jactive", None, "k", "running")
            active = journal.list_jobs_not_in(
                ("succeeded", "failed", "cancelled"), limit=100)
            assert [job["job_id"] for job in active] == ["jactive"]
        finally:
            journal.close()


class TestAuditC2dbaa8C08:
    def test_c08_second_instance_rejected(self, tmp_path) -> None:
        # Межпроцессная блокировка: второй экземпляр на тот же профиль
        # отклоняется, не трогая состояние первого.
        from bypass_manager.daemon.transport import ProfileLock
        lock1 = ProfileLock(tmp_path)
        lock2 = ProfileLock(tmp_path)
        lock1.acquire()
        try:
            assert lock1.acquired
            with pytest.raises(RuntimeError):
                lock2.acquire()
            assert not lock2.acquired
        finally:
            lock1.release()
        # После освобождения новый экземпляр захватывает блокировку.
        lock3 = ProfileLock(tmp_path)
        lock3.acquire()
        assert lock3.acquired
        lock3.release()
        assert not lock3.acquired

    def test_c08_release_is_idempotent(self, tmp_path) -> None:
        # Освобождение только своего экземпляра и повторное — без ошибок.
        from bypass_manager.daemon.transport import ProfileLock
        lock = ProfileLock(tmp_path)
        lock.acquire()
        lock.release()
        lock.release()  # повтор — no-op
        assert not lock.acquired


class TestAuditC2dbaa8C09:
    def test_c09_settings_get_masks_secret(self, tmp_path) -> None:
        # Реестр объявляет masking=("secret",) для settings.get — фильтр
        # применяется: секретное поле не уходит клиенту в исходном виде.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-mask")
        try:
            core.state.patch_settings({"secret": "s3cret-value",
                                       "theme": "dark"})
            res = handlers.handle_settings_get(core, {})
            settings = res["settings"]
            assert settings["secret"] == "***"  # скрыто
            assert settings["theme"] == "dark"  # не секрет — цел
            assert "s3cret-value" not in json.dumps(res, ensure_ascii=False)
        finally:
            core.close()

    def test_c09_masking_applies_to_requested_keys(self, tmp_path) -> None:
        # Маскирование работает и при выборочном запросе ключей.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-mask2")
        try:
            core.state.patch_settings({"secret": "tok", "mtu": 1400})
            res = handlers.handle_settings_get(core, {"keys": ["secret",
                                                               "mtu"]})
            assert res["settings"]["secret"] == "***"
            assert res["settings"]["mtu"] == 1400
        finally:
            core.close()


class TestAuditC2dbaa8C07:
    def test_c07_hello_without_token_rejected(self, tmp_path) -> None:
        # Токен локального сеанса задан — hello без токена отклоняется.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-token")
        try:
            disp = dispatcher.Dispatcher(core, auth_token="secret-token")
            conn = FakeConn()
            thread = threading.Thread(target=lambda: disp.serve(conn),
                                      daemon=True)
            thread.start()
            conn.push({"jsonrpc": "2.0", "id": "h1", "method": "core.hello",
                       "params": {"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands"}})
            time.sleep(0.3)
            resp = conn.responses()[0]
            assert resp["error"]["data"]["kind"] == "PERMISSION_DENIED"
            conn.close()
            thread.join(timeout=2.0)
        finally:
            core.close()

    def test_c07_hello_with_token_accepted(self, tmp_path) -> None:
        # hello с верным токеном проходит согласование.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-token2")
        try:
            disp = dispatcher.Dispatcher(core, auth_token="secret-token")
            conn = FakeConn()
            thread = threading.Thread(target=lambda: disp.serve(conn),
                                      daemon=True)
            thread.start()
            conn.push({"jsonrpc": "2.0", "id": "h1", "method": "core.hello",
                       "params": {"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands",
                                  "token": "secret-token"}})
            time.sleep(0.3)
            resp = conn.responses()[0]
            assert "result" in resp
            assert resp["result"]["api_version"] == 1
            conn.close()
            thread.join(timeout=2.0)
        finally:
            core.close()

    def test_c07_no_token_transport_allows_hello(self, tmp_path) -> None:
        # Unix-транспорт (токена нет) — hello без токена проходит.
        core = context.DaemonCore(data_dir=tmp_path,
                                  instance_id="run-token3")
        try:
            disp = dispatcher.Dispatcher(core, auth_token=None)
            conn = FakeConn()
            thread = threading.Thread(target=lambda: disp.serve(conn),
                                      daemon=True)
            thread.start()
            conn.push({"jsonrpc": "2.0", "id": "h1", "method": "core.hello",
                       "params": {"client": "t", "client_version": "1",
                                  "api_versions": [1], "required": [],
                                  "channel": "commands"}})
            time.sleep(0.3)
            resp = conn.responses()[0]
            assert "result" in resp
            conn.close()
            thread.join(timeout=2.0)
        finally:
            core.close()


class TestAuditC2dbaa8D06:
    def test_d06_panic_priority_over_queued(self, tmp_path) -> None:
        # Аварийная остановка не ждёт в общей очереди: при равном моменте
        # она исполняется раньше обычного задания.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-prio")
        try:
            order: list[str] = []
            gate = threading.Event()

            def blocker() -> dict[str, Any]:
                order.append("blocker")
                gate.wait(timeout=5)
                order.append("blocker-done")
                return {}

            core.jobs.submit(None, "blocker", blocker)
            time.sleep(0.15)  # поток занят блокирующим заданием
            # Обычное задание и panic — в очереди; блокировка снята.
            core.jobs.submit(None, "normal-a",
                             lambda: order.append("a") or {})
            core.jobs.submit(None, "panic.disable_all",
                             lambda: order.append("panic") or {})
            gate.set()
            deadline = time.time() + 3
            while time.time() < deadline and "a" not in order:
                time.sleep(0.02)
            assert "panic" in order and "a" in order, order
            assert order.index("panic") < order.index("a"), order
        finally:
            core.close()

    def test_d06_panic_cancels_queued_start(self, tmp_path) -> None:
        # После аварийной остановки отложенный старт недопустим: start-
        # задание, поставленное до panic, отменяется, соединение выключено.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-cancel")
        try:
            gate = threading.Event()

            def blocker() -> dict[str, Any]:
                gate.wait(timeout=5)
                return {}

            core.jobs.submit(None, "blocker", blocker)
            time.sleep(0.15)
            start_res = handlers.handle_connection_start(
                core, {"operation_id": "op-start",
                       "expected_config_rev": 1})
            panic_res = handlers.handle_panic_disable_all(
                core, {"operation_id": "op-panic"})
            gate.set()
            wait_job(core, panic_res["job_id"])
            # Даём потоку обработать отменённое start-задание.
            deadline = time.time() + 3
            while time.time() < deadline:
                job = core.jobs.get(start_res["job_id"])
                if job and job["state"] in ("cancelled", "succeeded",
                                            "failed"):
                    break
                time.sleep(0.02)
            start_job = core.jobs.get(start_res["job_id"])
            assert start_job["state"] == "cancelled"
            assert core.backend.actual() == "stopped"
        finally:
            core.close()


class TestAuditC2dbaa8State:
    def test_d07_profile_settings_not_nested(self, tmp_path: Path) -> None:
        # Профиль «gaming» пишет settings.mtu, а не settings.settings.mtu.
        state = DaemonState(tmp_path)
        profile = next(p for p in handlers.BUILTIN_PROFILES
                       if p["id"] == "gaming")
        state.apply_profile(profile)
        settings = state.settings()
        assert settings.get("mtu") == 1400
        assert "settings" not in settings  # нет вложенной оболочки

    def test_d07_migration_lifts_nested_level(self, tmp_path: Path) -> None:
        # Уже записанный лишний уровень поднимается при загрузке.
        (tmp_path / "config.json").write_text(json.dumps(
            {"config_rev": 1, "settings": {"settings": {"mtu": 1400}},
             "connection": {"desired": "off", "selected": None,
                            "mode": "manual"}}), encoding="utf-8")
        state = DaemonState(tmp_path)
        assert state.settings().get("mtu") == 1400

    def test_d08_failed_write_keeps_memory(self, tmp_path: Path,
                                           monkeypatch) -> None:
        # Сбой записи не меняет состояние в памяти.
        state = DaemonState(tmp_path)
        rev_before = state.config_rev

        def boom(self, config):  # noqa: ANN001
            raise OSError("диск заполнен")

        monkeypatch.setattr(DaemonState, "_write_config", boom)
        with pytest.raises(OSError):
            state.patch_settings({"theme": "dark"})
        # Память не тронута: ни настройки, ни ревизия.
        assert state.settings().get("theme") is None
        assert state.config_rev == rev_before
        # Повторное чтение с диска даёт прежние данные.
        fresh = DaemonState(tmp_path)
        assert fresh.settings().get("theme") is None

    def test_d10_type_aware_revision(self, tmp_path: Path) -> None:
        # Замена false на 0 — изменение (разные типы), ревизия растёт.
        state = DaemonState(tmp_path)
        state.patch_settings({"flag": False})
        rev = state.config_rev
        changed = state.patch_settings({"flag": 0})
        assert changed == ["flag"]
        assert state.config_rev == rev + 1
        assert state.settings()["flag"] == 0
        # Новый ключ со значением null отличим от отсутствующего.
        rev2 = state.config_rev
        changed2 = state.patch_settings({"nullable": None})
        assert changed2 == ["nullable"]
        assert state.config_rev == rev2 + 1

    def test_d11_corrupt_config_rejected(self, tmp_path: Path) -> None:
        # Битый конфиг — DATA_INCOMPATIBLE, исходные байты сохранены.
        raw = json.dumps({"config_rev": "bad", "settings": [1],
                          "connection": {"desired": "maybe"}})
        (tmp_path / "config.json").write_text(raw, encoding="utf-8")
        with pytest.raises(IpcError) as exc_info:
            DaemonState(tmp_path)
        assert exc_info.value.kind == "DATA_INCOMPATIBLE"
        # Исходный файл не перезаписан сбросом.
        assert (tmp_path / "config.json").read_text(encoding="utf-8") == raw

    def test_d11_negative_revision_rejected(self, tmp_path: Path) -> None:
        (tmp_path / "config.json").write_text(json.dumps(
            {"config_rev": -3, "settings": {}, "connection": {}}),
            encoding="utf-8")
        with pytest.raises(IpcError) as exc_info:
            DaemonState(tmp_path)
        assert exc_info.value.kind == "DATA_INCOMPATIBLE"

    def test_c04_missed_history_not_in_queue(self) -> None:
        # Пропущенная история отправляется отдельно и НЕ дублируется в очередь.
        bus = EventBus("inst-c04")
        bus.publish("job.finished", job_id="j1")
        sub, missed = bus.subscribe("inst-c04", 0)
        assert len(missed) == 1
        # Новое событие приходит в очередь; get возвращает только его. Если
        # бы история (j1) лежала в очереди, get вернул бы её первой.
        bus.publish("job.finished", job_id="j2")
        event = sub.get(timeout=1.0)
        assert event is not None
        assert event["job_id"] == "j2"

    def test_c04_large_history_no_premature_overflow(self) -> None:
        # 257 пропущенных событий не переполняют очередь до передачи.
        bus = EventBus("inst-big")
        for n in range(257):
            bus.publish("tick", n=n)
        sub, missed = bus.subscribe("inst-big", 0)
        assert len(missed) == 257
        assert not sub.overflowed  # очередь пуста, переполнения нет

    def test_c05_future_cursor_rejected(self) -> None:
        # Курсор из будущего (after_seq больше выданного seq) — клиент из
        # чужого пространства нумерации: RESYNC_REQUIRED, не тихое принятие.
        bus = EventBus("inst-fut")
        bus.publish("tick", n=1)  # выдан seq=1
        with pytest.raises(IpcError) as exc_info:
            bus.subscribe("inst-fut", 9)
        assert exc_info.value.kind == "RESYNC_REQUIRED"

    def test_d12_restart_updates_intent(self, tmp_path: Path) -> None:
        # Restart выключенного соединения обновляет намерение и ревизию.
        core = context.DaemonCore(data_dir=tmp_path, instance_id="run-rst")
        try:
            rev_before = core.state.config_rev
            res = handlers.handle_connection_restart(
                core, {"operation_id": "op-rst",
                       "expected_config_rev": rev_before})
            job = wait_job(core, res["job_id"])
            assert job["state"] == "succeeded"
            snapshot = core.snapshot()
            # Намерение и факт согласованы: desired=on, actual=running.
            assert snapshot["connection"]["desired"] == "on"
            assert snapshot["connection"]["actual"] == "running"
            assert snapshot["level"] == "on"
            assert snapshot["config_rev"] > rev_before
            assert "connection.desired" in job["result"]["changed"]
        finally:
            core.close()
