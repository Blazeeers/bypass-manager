"""Тесты транзакции обновления: фазы, успех, откат, политика (§5)."""

from __future__ import annotations

import json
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
    PhaseError,
    assert_transition,
    can_transition,
    needs_rollback,
)


def make_release(releases_dir: Path, release_id: str, version: str,
                 payload: dict[str, str]) -> None:
    d = releases_dir / release_id
    d.mkdir(parents=True, exist_ok=True)
    (d / "meta.json").write_text(json.dumps(
        {"release_id": release_id, "version": version, "channel": "stable",
         "payload": payload}), encoding="utf-8")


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


class TestPhaseMachine:
    def test_valid_transitions(self) -> None:
        assert can_transition("checking", "staging")
        assert can_transition("verifying", "committed")
        assert can_transition("switching", "rolling_back")

    def test_invalid_transition_raises(self) -> None:
        with pytest.raises(PhaseError):
            assert_transition("checking", "committed")

    def test_terminal_has_no_transitions(self) -> None:
        assert not can_transition("committed", "checking")
        assert needs_rollback("switching")
        assert not needs_rollback("checking")


class TestInstallSuccess:
    def test_commit_updates_active_version(self, env) -> None:
        updater, coord, _, updater_dir = env
        res = updater.install("op-1", "rel-2", "0.1.0")
        assert res["phase"] == PHASE_COMMITTED
        assert updater.status()["active_version"] == "0.2.0"
        assert ("prepare", res["transaction_id"]) in coord.calls
        assert ("commit", res["transaction_id"]) in coord.calls
        assert (updater_dir / "install" / "app.txt").read_text(
            encoding="utf-8") == "v2"

    def test_check_lists_compatible(self, env) -> None:
        updater, _, _, _ = env
        check = updater.check()
        assert check["candidates"][0]["release_id"] == "rel-2"
        assert check["candidates"][0]["compatible"] is True


class TestInstallFailure:
    def test_incompatible_candidate_fails_without_touching_core(
            self, env) -> None:
        updater, _, releases_dir, _ = env
        make_release(releases_dir, "rel-3", "9.9.9", {"app.txt": "v3"})
        updater.policy_set({"max_version": "1.0.0"})
        res = updater.install("op-2", "rel-3", "0.1.0")
        # Кандидат несовместим → failed, ядро не тронуто.
        assert res["phase"] == PHASE_FAILED
        assert updater.status()["active_version"] == "0.1.0"

    def test_verify_failure_rolls_back(self, env, monkeypatch) -> None:
        updater, coord, _, updater_dir = env
        # Подменим сверку: контрольная сумма не совпадёт.
        import bypass_manager_updater.updater as updater_mod
        monkeypatch.setattr(updater_mod, "compute_checksum",
                            lambda path: "mismatch")
        res = updater.install("op-3", "rel-2", "0.1.0")
        assert res["phase"] == PHASE_ROLLED_BACK
        # Координатор получил abort (откат после затрагивания ядра).
        assert any(call[0] == "abort" for call in coord.calls), coord.calls

    def test_expected_version_mismatch(self, env) -> None:
        updater, _, _, _ = env
        with pytest.raises(UpdateError):
            updater.install("op-4", "rel-2", "9.9.9")


class TestPolicy:
    def test_policy_roundtrip(self, env) -> None:
        updater, _, _, _ = env
        updater.policy_set({"channel": "beta", "auto_update": True})
        policy = updater.policy_get()
        assert policy["channel"] == "beta"
        assert policy["auto_update"] is True

    def test_invalid_policy_field(self, env) -> None:
        updater, _, _, _ = env
        with pytest.raises(ValueError):
            updater.policy_set({"unknown_field": 1})

    def test_compatibility_range(self, env) -> None:
        updater, _, releases_dir, _ = env
        make_release(releases_dir, "rel-015", "0.1.5", {"app.txt": "v"})
        make_release(releases_dir, "rel-030", "0.3.0", {"app.txt": "v"})
        updater.policy_set({"min_version": "0.1.0", "max_version": "0.2.0"})
        check = updater.check()
        compat = {c["release_id"]: c["compatible"]
                  for c in check["candidates"]}
        assert compat["rel-015"] is True
        assert compat["rel-030"] is False


class TestRollbackScenario:
    """Критерий независимости (P5): unchanged клиент проходит A → B → A."""

    def test_install_b_then_rollback_returns_to_a(self, env) -> None:
        updater, coord, _, updater_dir = env
        # Исходная версия A: файлы в каталоге установки.
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        # Установка B (0.2.0) поверх A.
        res = updater.install("op-ab", "rel-2", "0.1.0")
        assert res["phase"] == PHASE_COMMITTED
        assert updater.status()["active_version"] == "0.2.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v2"
        # Возврат к A: откат закоммиченной транзакции.
        rb = updater.rollback("op-rb")
        assert rb["phase"] == PHASE_ROLLED_BACK
        assert updater.status()["active_version"] == "0.1.0"
        assert (install_dir / "app.txt").read_text(encoding="utf-8") == "v1"
        # Закоммиченную транзакцию не отменяли у демона (abort не вызывался).
        assert not any(call[0] == "abort" for call in coord.calls), coord.calls

    def test_double_rollback_rejected(self, env) -> None:
        updater, _, _, updater_dir = env
        install_dir = updater_dir / "install"
        install_dir.mkdir(parents=True)
        (install_dir / "app.txt").write_text("v1", encoding="utf-8")
        updater.install("op-ab", "rel-2", "0.1.0")
        updater.rollback("op-rb1")
        # Повторный откат той же транзакции отклоняется.
        with pytest.raises(UpdateError):
            updater.rollback("op-rb2")


class _VersionCoordinator(NullCoordinator):
    """Координатор с версией РАБОТАЮЩЕГО ядра (аудит c2dbaa8, U04)."""

    def __init__(self, running: str | None) -> None:
        super().__init__()
        self.running = running

    def running_core_version(self) -> str | None:
        return self.running


def _mk_updater(tmp_path: Path, coord, version: str = "0.1.0") -> Updater:
    releases_dir = tmp_path / "releases"
    releases_dir.mkdir(exist_ok=True)
    make_release(releases_dir, "rel-2", "0.2.0", {"app.txt": "v2"})
    source = SimulatedReleaseSource(releases_dir)
    return Updater(data_dir=tmp_path / "updater", release_source=source,
                   coordinator=coord, active_version=version)


class TestRunningCoreVerification:
    """Аудит c2dbaa8, U04: смену версии доказывает РАБОТАЮЩИЙ экземпляр.

    Статус обновлятора не должен считать маркер/файл на диске доказательством
    смены работающего ядра: версию берут у запущенного экземпляра (через
    координатор), и расхождение означает, что смена не подтверждена.
    """

    def test_disk_switch_does_not_confirm_running(self, tmp_path: Path) -> None:
        coord = _VersionCoordinator("0.1.0")  # демон не перезапущен
        updater = _mk_updater(tmp_path, coord)
        updater.install("op-1", "rel-2", "0.1.0")
        status = updater.status()
        # Файл на диске уже новый, работающее ядро — ещё старое.
        assert status["active_version"] == "0.2.0"
        assert status["running_version"] == "0.1.0"
        assert status["switch_confirmed"] is False

    def test_confirmed_after_running_instance_matches(self, tmp_path: Path) -> None:
        coord = _VersionCoordinator("0.1.0")
        updater = _mk_updater(tmp_path, coord)
        updater.install("op-1", "rel-2", "0.1.0")
        assert updater.status()["switch_confirmed"] is False
        # Демон перезапущен новым ядром: версия работающего экземпляра
        # догнала установку.
        coord.running = "0.2.0"
        assert updater.status()["switch_confirmed"] is True

    def test_commit_records_running_version_snapshot(self, tmp_path: Path) -> None:
        coord = _VersionCoordinator("0.1.0")  # на коммите работающее — старое
        updater = _mk_updater(tmp_path, coord)
        res = updater.install("op-1", "rel-2", "0.1.0")
        # Транзакция фиксирует версию РАБОТАЮЩЕГО экземпляра на момент коммита.
        assert res["running_version"] == "0.1.0"
        assert res["version"] == "0.2.0"
        assert updater.status()["transaction"]["running_version"] == "0.1.0"

    def test_null_coordinator_does_not_confirm(self, env) -> None:
        # NullCoordinator (демона нет): версия работающего ядра неизвестна —
        # смена не подтверждается.
        updater, _, _, _ = env
        status = updater.status()
        assert status["running_version"] is None
        assert status["switch_confirmed"] is False

    def test_ipc_coordinator_takes_version_from_running_instance(
            self) -> None:
        # Аудит c2dbaa8, U04: IPC-координатор берёт версию у запущного
        # экземпляра (core.health), а не с маркера на диске.
        from bypass_manager_updater.coordinator import IpcDaemonCoordinator

        class FakeClient:
            def __init__(self) -> None:
                self.calls: list[tuple[str, dict]] = []

            def call(self, method: str, params: dict) -> dict:
                self.calls.append((method, params))
                return {"version": "0.3.0", "instance_id": "inst-new"}

        coord = IpcDaemonCoordinator("/fake/data-dir")
        # Клиент подставлен в обход connect: проверяем сам запрос версии.
        coord._client = FakeClient()  # type: ignore[assignment]
        assert coord.running_core_version() == "0.3.0"
        assert coord._client.calls == [("core.health", {})]  # type: ignore
