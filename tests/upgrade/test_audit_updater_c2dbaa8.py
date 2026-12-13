"""Регрессии аудита c2dbaa8 для обновлятора: U01, U02, U03, U06.

Сценарии из отчёта: откат без резервной копии, пустой выпуск,
одновременные откат и установка, сбой резервного копирования.
"""

from __future__ import annotations

import json
import shutil
import threading
import time
from pathlib import Path

import pytest
from bypass_manager_updater import (
    NullCoordinator,
    SimulatedReleaseSource,
    UpdateError,
    Updater,
)
from bypass_manager_updater.phases import (
    PHASE_COMMITTED,
    PHASE_FAILED,
    PHASE_ROLLED_BACK,
    PHASE_SWITCHING,
)
from bypass_manager_updater.releases import Release


def make_release(releases_dir: Path, release_id: str, version: str,
                 payload: dict[str, str]) -> None:
    d = releases_dir / release_id
    d.mkdir(parents=True, exist_ok=True)
    (d / "meta.json").write_text(json.dumps(
        {"release_id": release_id, "version": version, "channel": "stable",
         "payload": payload}), encoding="utf-8")


def make_empty_release(releases_dir: Path, release_id: str,
                       version: str) -> None:
    # Выпуск с одной записью версии и БЕЗ файлов полезной нагрузки.
    make_release(releases_dir, release_id, version, {})


@pytest.fixture
def env(tmp_path: Path):
    releases_dir = tmp_path / "releases"
    updater_dir = tmp_path / "updater"
    releases_dir.mkdir()
    make_release(releases_dir, "rel-2", "0.2.0", {"app.txt": "v2"})
    source = SimulatedReleaseSource(releases_dir)
    coord = NullCoordinator()
    updater = Updater(data_dir=updater_dir, release_source=source,
                      coordinator=coord, active_version="0.1.0")
    return updater, coord, releases_dir, updater_dir


class TestAuditC2dbaa8Updater:
    def test_u01_rollback_without_backup_keeps_install(
            self, env) -> None:
        # Откат без резервной копии НЕ удаляет действующую установку:
        # B остаётся на месте, откат объявляется невозможным.
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        updater.install("op-ab", "rel-2", "0.1.0")
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v2"
        # Имитация потери резервной копии.
        shutil.rmtree(updater_dir / "backup")
        rb = updater.rollback("op-rb")
        assert rb["phase"] == PHASE_FAILED
        assert "откат невозможен" in (rb["error"] or "")
        # Действующая установка сохранена, каталог не опустел.
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v2"
        assert updater.status()["active_version"] == "0.2.0"

    def test_u01_rollback_with_corrupt_backup_keeps_install(
            self, env) -> None:
        # Неполная/повреждённая копия тоже не трогает активную установку.
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        updater.install("op-ab", "rel-2", "0.1.0")
        # Повредим копию: подменем файл, не совпадающий с контрольной суммой.
        backup_dir = updater_dir / "backup"
        (backup_dir / "app.txt").write_text("corrupt", encoding="utf-8")
        rb = updater.rollback("op-rb")
        assert rb["phase"] == PHASE_FAILED
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v2"

    def test_u02_empty_release_rejected(self, env) -> None:
        # Пустой выпуск (только meta.json) не подтверждается: действующая
        # версия и установка сохраняются.
        updater, coord, releases_dir, updater_dir = env
        make_empty_release(releases_dir, "rel-empty", "0.1.5")
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        res = updater.install("op-empty", "rel-empty", "0.1.0")
        assert res["phase"] == PHASE_FAILED
        assert "пуст" in (res["error"] or "")
        assert updater.status()["active_version"] == "0.1.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v1"
        # Пауза демона не ставилась (отказ до draining) — abort не нужен.
        assert not any(call[0] == "abort" for call in coord.calls)

    def test_u03_rollback_during_publication_blocked(self, env) -> None:
        # Отмена на неделимой стадии публикации (switching) блокируется.
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        updater.install("op-ab", "rel-2", "0.1.0")
        # Транзакция «застыла» на стадии публикации.
        updater._transaction.phase = PHASE_SWITCHING
        with pytest.raises(UpdateError) as exc_info:
            updater.rollback("op-rb")
        assert exc_info.value.kind == "BUSY"

    def test_u03_concurrent_install_rollback_consistent(self, tmp_path) -> None:
        # Одновременные установка и откат: единый владелец операций даёт
        # согласованный итог, а не «committed + версия 2.0.0 + маркер A».
        releases_dir = tmp_path / "releases"
        releases_dir.mkdir()
        make_release(releases_dir, "rel-2", "0.2.0", {"app.txt": "v2"})
        updater_dir = tmp_path / "updater"
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        gate = threading.Event()
        calls: list[tuple[str, str]] = []

        class BlockingCoordinator:
            # Сигнатура следует за протоколом DaemonCoordinator (аудит
            # d5d0ed4, U07: prepare_update принимает allow_interrupt).
            def prepare_update(self, tx: str,
                               allow_interrupt: bool = True) -> dict:
                calls.append(("prepare", tx))
                return {}

            def commit_update(self, tx: str) -> dict:
                calls.append(("commit", tx))
                gate.wait(timeout=5)
                return {}

            def abort_update(self, tx: str) -> dict:
                calls.append(("abort", tx))
                return {}

        updater = Updater(
            data_dir=updater_dir,
            release_source=SimulatedReleaseSource(releases_dir),
            coordinator=BlockingCoordinator(),  # type: ignore[arg-type]
            active_version="0.1.0")
        install_result: dict = {}
        rollback_result: dict = {}

        def do_install() -> None:
            install_result["res"] = updater.install("op-i", "rel-2",
                                                    "0.1.0")

        def do_rollback() -> None:
            rollback_result["res"] = updater.rollback("op-rb")

        thread_install = threading.Thread(target=do_install)
        thread_install.start()
        # Ждём, пока установка дойдёт до блокирующего commit.
        deadline = time.time() + 3
        while time.time() < deadline and \
                not any(call[0] == "commit" for call in calls):
            time.sleep(0.02)
        thread_rollback = threading.Thread(target=do_rollback)
        thread_rollback.start()
        time.sleep(0.25)
        # Откат ждёт владельца операций — не завершён во время установки.
        assert "res" not in rollback_result
        gate.set()  # освобождаем commit
        thread_install.join(timeout=5)
        thread_rollback.join(timeout=5)
        # Согласованный итог: установка закоммичена, затем откат вернул A.
        assert install_result["res"]["phase"] == PHASE_COMMITTED
        assert rollback_result["res"]["phase"] == PHASE_ROLLED_BACK
        assert updater.status()["active_version"] == "0.1.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v1"

    def test_u12_numeric_version_sorting(self, env) -> None:
        # Числовой порядок: 10.0.0 новее 2.0.0 (раньше строковая сортировка
        # ставила 2.0.0 перед 10.0.0).
        updater, _, releases_dir, _ = env
        make_release(releases_dir, "rel-10", "10.0.0", {"app.txt": "v10"})
        make_release(releases_dir, "rel-2b", "2.0.0", {"app.txt": "v2"})
        check = updater.check()
        versions = [c["version"] for c in check["candidates"]]
        assert versions.index("10.0.0") < versions.index("2.0.0")

    def test_u12_v_prefix_not_zero(self, env) -> None:
        # Префикс v9.0.0 — это 9.0.0, а не 0.0.0: верхняя граница 1.0.0
        # такого кандидата не пропускает.
        updater, _, releases_dir, _ = env
        make_release(releases_dir, "rel-v9", "v9.0.0", {"app.txt": "v9"})
        updater.policy_set({"max_version": "1.0.0"})
        check = updater.check()
        compat = {c["release_id"]: c["compatible"]
                  for c in check["candidates"]}
        assert compat["rel-v9"] is False

    def test_u12_policy_version_type_validated(self, env) -> None:
        # max_version=3 (int) отклоняется на записи, а не падает в check().
        updater, _, _, _ = env
        with pytest.raises(ValueError):
            updater.policy_set({"max_version": 3})

    def test_u12_policy_version_order_validated(self, env) -> None:
        # min_version > max_version отклоняется.
        updater, _, _, _ = env
        with pytest.raises(ValueError):
            updater.policy_set({"min_version": "2.0.0", "max_version": "1.0.0"})

    def test_u05_rollback_survives_restart(self, tmp_path) -> None:
        # История установки и возможность отката переживают перезапуск:
        # новый Updater с тем же каталогом восстанавливает транзакцию.
        releases_dir = tmp_path / "releases"
        releases_dir.mkdir()
        make_release(releases_dir, "rel-2", "0.2.0", {"app.txt": "v2"})
        updater_dir = tmp_path / "updater"
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        source = SimulatedReleaseSource(releases_dir)
        coord = NullCoordinator()
        updater = Updater(data_dir=updater_dir, release_source=source,
                          coordinator=coord, active_version="0.1.0")
        updater.install("op-ab", "rel-2", "0.1.0")
        assert updater.status()["active_version"] == "0.2.0"
        # «Перезапуск»: новый экземпляр с тем же каталогом.
        updater2 = Updater(data_dir=updater_dir, release_source=source,
                           coordinator=NullCoordinator(),
                           active_version="0.2.0")
        assert updater2.status()["transaction"] is not None
        rb = updater2.rollback("op-rb")
        assert rb["phase"] == PHASE_ROLLED_BACK
        assert updater2.status()["active_version"] == "0.1.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v1"

    def test_u09_install_retry_idempotent(self, env) -> None:
        # Повторная установка с тем же operation_id возвращает прежний
        # результат и не исполняет транзакцию заново (координатор не дёргается
        # второй раз, итог согласован с версией и маркером на диске).
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        first = updater.install("op-same", "rel-2", "0.1.0")
        assert first["phase"] == PHASE_COMMITTED
        prepare_before = sum(1 for c in coord.calls if c[0] == "prepare")
        commit_before = sum(1 for c in coord.calls if c[0] == "commit")
        # Повтор с тем же operation_id и прежней ожидаемой версией.
        second = updater.install("op-same", "rel-2", "0.1.0")
        assert second["phase"] == PHASE_COMMITTED
        assert second["transaction_id"] == first["transaction_id"]
        assert updater.status()["active_version"] == "0.2.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v2"
        # Координатор не вызывался повторно.
        assert sum(1 for c in coord.calls if c[0] == "prepare") \
            == prepare_before
        assert sum(1 for c in coord.calls if c[0] == "commit") \
            == commit_before

    def test_u09_different_operation_installs_again(self, env) -> None:
        # Другой operation_id — новая установка (не replay).
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        first = updater.install("op-1", "rel-2", "0.1.0")
        # Возврат к A, затем новая установка другим operation_id.
        updater.rollback("op-rb")
        second = updater.install("op-2", "rel-2", "0.1.0")
        assert second["phase"] == PHASE_COMMITTED
        assert second["transaction_id"] != first["transaction_id"]

    def test_u13_release_id_traversal_rejected(self, tmp_path) -> None:
        # ID выпуска с path traversal отклоняется — путь не выходит за корень.
        source = SimulatedReleaseSource(tmp_path / "releases")
        release = Release(release_id="../evil", version="1.0.0")
        with pytest.raises(ValueError):
            source.stage(release, tmp_path / "staging")

    def test_u13_payload_traversal_rejected(self, tmp_path) -> None:
        # Имя файла полезной нагрузки с traversal отклоняется.
        releases_dir = tmp_path / "releases"
        releases_dir.mkdir()
        make_release(releases_dir, "rel-bad", "1.0.0", {"../evil.txt": "x"})
        source = SimulatedReleaseSource(releases_dir)
        release = source.find("rel-bad")
        assert release is not None
        with pytest.raises(ValueError):
            source.stage(release, tmp_path / "staging")

    def test_q01_coordinator_diagnoses_missing_client(self, monkeypatch) -> None:
        # Аудит c2dbaa8, Q01: без IPC-клиента координатор диагностирует
        # отсутствие командой установки, а не голым ModuleNotFoundError.
        import sys

        from bypass_manager_updater.coordinator import IpcDaemonCoordinator
        monkeypatch.setitem(sys.modules, "bypass_manager_ipc", None)
        coord = IpcDaemonCoordinator("/fake/data-dir")
        with pytest.raises(UpdateError) as exc_info:
            coord.prepare_update("tx-1")
        assert exc_info.value.kind == "IPC_CLIENT_MISSING"
        assert "bypass-manager-updater[ipc]" in str(exc_info.value)

    def test_u14_checksum_distinguishes_file_sets(self, tmp_path) -> None:
        # Разные наборы файлов — разные суммы: файл «a»/«bc» и «ab»/«c»
        # раньше давали одинаковые байты на вход хеширования.
        from bypass_manager_updater.releases import compute_checksum
        d1 = tmp_path / "d1"
        d1.mkdir()
        (d1 / "a").write_text("bc", encoding="utf-8")
        d2 = tmp_path / "d2"
        d2.mkdir()
        (d2 / "ab").write_text("c", encoding="utf-8")
        assert compute_checksum(d1) != compute_checksum(d2)

    def test_u06_backup_failure_releases_pause(self, env, monkeypatch) -> None:
        # Сбой резервного копирования после паузы: пауза снимается (abort
        # вызван), демон не остаётся на паузе.
        updater, coord, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")

        def boom(self):  # noqa: ANN001 — имитация ошибки диска
            raise OSError("диск заполнен")

        import bypass_manager_updater.updater as updater_mod
        monkeypatch.setattr(updater_mod.Updater, "_backup_current", boom)
        res = updater.install("op-bk", "rel-2", "0.1.0")
        # Ядро затрагнуто паузой → откат снял её, несмотря на отсутствие копии.
        assert res["phase"] == PHASE_ROLLED_BACK
        assert any(call[0] == "abort" for call in coord.calls), coord.calls
        assert any(call[0] == "prepare" for call in coord.calls), coord.calls
