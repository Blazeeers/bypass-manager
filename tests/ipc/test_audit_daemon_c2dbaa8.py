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
        from bypass_manager.daemon.journal import (
            JOURNAL_FILENAME, JournalStore)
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